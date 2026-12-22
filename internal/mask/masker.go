package mask

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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
		return schema.Text(shift(c, original.Data, d.MaxDays, sum)), nil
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
			out = string(sum[:min(l.length, 16)])
			if c.DataType == "binary" {
				// The full width, so that MySQL adds no padding of its own.
				out = string(sum[:min(l.length, len(sum))])
				out += strings.Repeat("\x00", l.length-len(out))
			}
		default:
			out = letters(sum, min(l.length, 26))
		}
	case UUID:
		out = uuidData(c, l, original.Data, sum)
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

// shift moves a date by 1 to days days in either direction. Each distinct date
// moves by its own distance: one common distance would reveal every date as soon
// as a single real one is known. The price is that the order of dates changes.
// The time of day moves too, because an exact time finds the original row again.
func shift(c schema.Column, original string, days int, sum []byte) string {
	const zero = "0000-00-00"
	layout := time.DateOnly
	if c.DataType != "date" {
		layout = "2006-01-02 15:04:05"
	}
	at, err := time.Parse(layout, original) // Accepts a fraction as well.
	if err != nil {
		// A zero date, or an impossible one such as 2023-01-00. The latter still
		// holds real data, so both become the zero date.
		if c.DataType == "date" {
			return zero
		}
		return zero + " 00:00:00"
	}
	const day = 24 * 60 * 60
	number := binary.BigEndian.Uint64(sum)
	move := time.Duration(number%uint64(days)+1) * day * time.Second
	if c.DataType != "date" {
		move = time.Duration(number%(uint64(days-1)*day+1)+day) * time.Second
	}
	if sum[8]&1 == 1 {
		move = -move
	}
	moved := at.Add(move)
	if !inRange(c, moved) {
		moved = at.Add(-move)
	}
	out := moved.Format(layout)
	// Replace the fraction by one of the same length, unless it is all zeros.
	if _, fraction, found := strings.Cut(original, "."); found {
		if strings.Trim(fraction, "0") != "" {
			digits := fmt.Sprintf("%020d", binary.BigEndian.Uint64(sum[16:]))
			fraction = digits[len(digits)-len(fraction):]
		}
		out += "." + fraction
	}
	return out
}

func inRange(c schema.Column, at time.Time) bool {
	if c.DataType == "timestamp" {
		low := time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC)
		high := time.Date(2038, 1, 19, 3, 14, 8, 0, time.UTC)
		return !at.Before(low) && at.Before(high)
	}
	return at.Year() >= 1 && at.Year() <= 9999
}
