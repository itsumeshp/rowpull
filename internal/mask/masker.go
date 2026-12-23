package mask

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// KeyVariable is the environment variable with the optional stable key.
const KeyVariable = "ROWPULL_MASK_KEY"

// MinKeyLength is the shortest accepted stable key, in bytes.
const MinKeyLength = 32

const (
	// DefaultShiftDays is used when a date_shift decision names no max_days.
	DefaultShiftDays = 180
	maxShiftDays     = 3650
	redacted         = "[redacted]"
	emailDomain      = "@example.test" // .test is reserved and never delivered.
)

// Masker computes masked values. Equal inputs give equal outputs for one key.
type Masker struct{ key []byte }

// NewMasker uses the given key, or a random one when it is empty. The error
// does not contain the key.
func NewMasker(key string) (*Masker, error) {
	if key == "" {
		random := make([]byte, sha256.Size)
		if _, err := rand.Read(random); err != nil {
			return nil, fmt.Errorf("make a random mask key: %w", err)
		}
		return &Masker{random}, nil
	}
	if len(key) < MinKeyLength {
		return nil, fmt.Errorf("%s is too short, it needs at least %d bytes, for example from: openssl rand -hex 32", KeyVariable, MinKeyLength)
	}
	return &Masker{[]byte(key)}, nil
}

// limits is what a masked value must fit in. Columns tied together by
// relations share the smallest limits, so that they also share the results.
type limits struct {
	length int
	max    uint64
}

func columnLimits(c schema.Column) limits {
	l := limits{length: c.Length}
	switch c.Kind {
	case schema.KindInt, schema.KindBit:
		l.max = intMax(c)
	case schema.KindDecimal:
		l.max = pow10(min(c.Precision-c.Scale, 18)) - 1
	}
	return l
}

func pow10(n int) uint64 {
	p := uint64(1)
	for range n {
		p *= 10
	}
	return p
}

// digest is the only place where the key is used. The action keeps the results
// of different masks unrelated.
func (m *Masker) digest(a Action, input string) []byte {
	h := hmac.New(sha256.New, m.key)
	h.Write([]byte(a))
	h.Write([]byte{0})
	h.Write([]byte(input))
	return h.Sum(nil)
}

// value masks one value. For text, input is the collation key of the original,
// so values that MySQL treats as equal get the same mask. NULL stays NULL, and
// text that is equal to an empty string becomes an empty string.
func (m *Masker) value(d Decision, c schema.Column, l limits, original schema.Value, input string) (schema.Value, error) {
	if !original.Valid {
		return original, nil
	}
	isText := c.Kind == schema.KindString
	if d.Action == IP && original.Data == "" {
		return original, nil
	}
	if isText && d.Action != Fixed && d.Action != Null && (input == "" || original.Data == "") {
		return schema.Text(""), nil
	}
	sum := m.digest(d.Action, input)
	number := binary.BigEndian.Uint64(sum)
	var out string
	switch d.Action {
	case Null:
		return schema.Value{}, nil
	case Fixed:
		out = fixedData(c, d.Value)
	case Redact:
		out = redactedData(c)
	case DateShift:
		return schema.Text(shift(c, original.Data, m.shiftDays(d.MaxDays))), nil
	case Hash:
		switch c.Kind {
		case schema.KindInt, schema.KindBit, schema.KindDecimal:
			if l.max == 0 {
				return schema.Value{}, errors.New("the column has no room for a masked number")
			}
			out = strconv.FormatUint(number%l.max+1, 10)
			if l.max == math.MaxUint64 {
				out = strconv.FormatUint(max(number, 1), 10)
			}
		case schema.KindBinary:
			size := min(l.length, 16)
			switch c.DataType {
			case "binary": // The full width, so that MySQL adds no padding of its own.
				size = l.length
			case "varbinary": // As long as the original, but not so short that many are equal.
				size = max(len(original.Data), min(l.length, 4))
				if original.Data == "" {
					size = 0
				}
			}
			out = string(m.bytes(input, sum, size))
		default:
			out = letters(sum, min(l.length, 26))
		}
	case UUID:
		out = uuidData(c, l, original.Data, sum)
	case IP:
		out = ipData(c, l, original.Data, sum)
	case Email:
		out = "u" + letters(sum, min(l.length-len(emailDomain)-1, 16)) + emailDomain
	case Phone:
		digits := min(l.length-4, 10)
		out = fmt.Sprintf("+999%0*d", digits, number%pow10(digits))
	case PersonName:
		if l.length < 15 {
			out = word(sum, min(l.length/2, 5))
		} else {
			out = word(sum, 3) + " " + word(sum[8:], 4)
		}
	case StreetAddress:
		out = strconv.FormatUint(number%999+1, 10) + " " + word(sum[8:], 4) + " Street"
	default:
		return schema.Value{}, fmt.Errorf("no mask for action %q", d.Action)
	}
	if isText && c.Enum == nil && utf8.RuneCountInString(out) > c.Length {
		return schema.Value{}, errors.New("a masked value is too long for the column")
	}
	return schema.Text(out), nil
}

// bytes returns the hash of an input in any size. The first ones are sum.
func (m *Masker) bytes(input string, sum []byte, size int) []byte {
	out := sum
	for n := 1; len(out) < size; n++ {
		out = append(out, m.digest(Hash, strconv.Itoa(n)+"\x00"+input)...)
	}
	return out[:size]
}

func letters(sum []byte, n int) string {
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum))[:n]
}

// word invents a pronounceable name. Real name lists would sometimes give a
// person their own name back.
func word(sum []byte, syllables int) string {
	const consonants, vowels = "bdfgklmnprstvz", "aeiou"
	var b strings.Builder
	for i := range syllables {
		n := int(sum[i])
		b.WriteByte(consonants[n%len(consonants)])
		b.WriteByte(vowels[n/len(consonants)%len(vowels)])
	}
	w := b.String()
	return strings.ToUpper(w[:1]) + w[1:]
}

func redactedData(c schema.Column) string {
	switch {
	case c.Kind == schema.KindJSON:
		return "{}"
	case c.Kind == schema.KindBinary:
		return ""
	case c.Length < len(redacted):
		return "x"
	default:
		return redacted
	}
}

// fixedData converts the text of the policy to the stored form. Compatible has
// already accepted the value.
func fixedData(c schema.Column, value string) string {
	if c.Kind == schema.KindBinary {
		return parseHex(value)
	}
	return value
}

// shiftDays is the distance of all dates with the same max_days: 1 to days whole days,
// in one direction. It comes from the key alone, so the order of dates and the time
// between them stay right in all tables. The price is that one known date gives away
// the others.
func (m *Masker) shiftDays(days int) int {
	sum := m.digest(DateShift, strconv.Itoa(days))
	n := int(binary.BigEndian.Uint64(sum)%uint64(days)) + 1
	if sum[8]&1 == 1 {
		return -n
	}
	return n
}

var dateText = regexp.MustCompile(`^(\d{4})-(\d\d)-(\d\d)(?: (\d\d:\d\d:\d\d)(\.\d+)?)?$`)

// shift moves a date by whole days. The time of day stays. A date that would leave the
// range of its type stops at the limit, so two of them can become equal, but none
// overtakes another.
func shift(c schema.Column, original string, days int) string {
	layout, zero := time.DateTime, "0000-00-00 00:00:00"
	if c.DataType == "date" {
		layout, zero = time.DateOnly, "0000-00-00"
	}
	part := dateText.FindStringSubmatch(original)
	if part == nil || part[1]+part[2]+part[3] == "00000000" {
		return zero // A zero date says nothing, so it stays one.
	}
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	// Dates such as 2023-01-00 and 2023-02-31 can exist with some settings of MySQL.
	// They count as the nearest real day.
	year, month, day := number(part[1]), min(max(number(part[2]), 1), 12), max(number(part[3]), 1)
	day = min(day, time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day())
	clock, err := time.Parse(time.TimeOnly, cmp.Or(part[4], "00:00:00"))
	if err != nil {
		return zero
	}
	at := time.Date(year, time.Month(month), day, clock.Hour(), clock.Minute(), clock.Second(), 0, time.UTC).AddDate(0, 0, days)
	fraction := part[5]
	if low, high := dateRange(c); at.Before(low) {
		at, fraction = low, strings.Repeat("0", max(0, len(fraction)-1))
	} else if at.After(high) {
		at, fraction = high, strings.Repeat("9", max(0, len(fraction)-1))
	}
	if fraction != "" {
		fraction = "." + strings.TrimPrefix(fraction, ".")
	}
	return at.Format(layout) + fraction
}

// dateRange returns the first and the last second that a type can hold.
func dateRange(c schema.Column) (low, high time.Time) {
	switch c.DataType {
	case "timestamp":
		return time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC), time.Date(2038, 1, 19, 3, 14, 7, 0, time.UTC)
	case "date":
		return time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
}

func inRange(c schema.Column, at time.Time) bool {
	low, high := dateRange(c)
	return !at.Before(low) && !at.After(high)
}
