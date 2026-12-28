// Package mask replaces column values with fake ones after the slice has been
// collected and before any SQL is written.
package mask

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Action says what happens to a column.
type Action string

// All actions. Keep and Review are decisions, the others are masks.
const (
	Keep          Action = "keep"           // Reviewed, exported as it is.
	Review        Action = "review"         // Undecided, blocks the export.
	Email         Action = "email"          // u....@example.test
	PersonName    Action = "person_name"    // Two invented words.
	Phone         Action = "phone"          // +999..., a country code nobody has.
	StreetAddress Action = "street_address" // A number and an invented street.
	Redact        Action = "redact"         // The same placeholder everywhere.
	Hash          Action = "hash"           // Opaque text, number or bytes.
	UUID          Action = "uuid"           // A valid random-looking UUID.
	IP            Action = "ip"             // An address that nobody has.
	Null          Action = "null"           // NULL.
	Fixed         Action = "fixed"          // A value from the policy.
	DateShift     Action = "date_shift"     // Moved by a common number of days, up to MaxDays.
)

// Known reports whether a is one of the actions above.
func (a Action) Known() bool {
	switch a {
	case Keep, Review, Email, PersonName, Phone, StreetAddress, Redact, Hash, UUID, IP, Null, Fixed, DateShift:
		return true
	}
	return false
}

// constant reports whether every value becomes the same one.
func (a Action) constant() bool { return a == Redact || a == Fixed }

// Joinable reports whether the mask gives different values enough distinct
// results to be used on columns that relations tie together.
func (a Action) Joinable() bool { return a == Hash || a == UUID || a == IP || a == Email || a == Phone }

// Decision is an action with its parameters. Decisions are comparable.
type Decision struct {
	Action  Action
	Value   string // Fixed only.
	MaxDays int    // DateShift only.
	// AllowLeftovers accepts originals of masked columns in a kept column.
	AllowLeftovers bool // Keep only.
	// Personal says that a person decided to show a column that looks personal.
	Personal bool // Keep only.
}

// Plain returns the decision without what was accepted for one column only. Other
// columns never inherit that.
func (d Decision) Plain() Decision {
	d.AllowLeftovers, d.Personal = false, false
	return d
}

// Masks reports whether the decision changes values.
func (d Decision) Masks() bool { return d.Action != "" && d.Action != Keep && d.Action != Review }

// Shortest column that each text mask fits in with enough distinct results.
const (
	minEmail  = 22 // u + 8 characters + @example.test
	minName   = 6
	minPhone  = 10 // +999 + 6 digits
	minStreet = 20
	minUUID   = 32 // Without dashes. With dashes it is dashedUUID.
	minIP     = 15 // 255.255.255.255
)

// Sizes of IP addresses.
const (
	ipv4Bytes   = 4
	ipv6Bytes   = 16
	longestIPv6 = 39 // Eight groups of four digits.
)

// Compatible reports why a decision cannot be used on a column. It needs no
// row, so that a bad policy is found before anything is read. Messages never
// contain the fixed value.
func Compatible(t *schema.Table, col int, d Decision) error {
	c := t.Columns[col]
	if c.Generated {
		return errors.New("generated columns are not exported, remove the entry")
	}
	if d.Action == Keep || d.Action == Review {
		return nil
	}
	if d.Action.constant() {
		if name, ok := aloneInUnique(t, col); ok {
			return fmt.Errorf("%s gives every row the same value, but unique index %s needs different ones", d.Action, name)
		}
	}
	text := c.Kind == schema.KindString && c.Enum == nil && !strings.EqualFold(c.DataType, "set")
	needText := func(length int) error {
		if !text {
			return fmt.Errorf("%s needs a text column, this one is %s", d.Action, c.DataType)
		}
		if c.Length < length {
			return fmt.Errorf("%s needs a length of at least %d, this column has %d", d.Action, length, c.Length)
		}
		return nil
	}
	switch d.Action {
	case Email:
		return needText(minEmail)
	case PersonName:
		return needText(minName)
	case Phone:
		return needText(minPhone)
	case StreetAddress:
		return needText(minStreet)
	case Redact:
		if text || c.Kind == schema.KindJSON || c.Kind == schema.KindBinary {
			return nil
		}
	case Hash:
		switch {
		case text && c.Length > 0, c.Kind == schema.KindBinary && c.Length > 0, c.Kind == schema.KindBit,
			c.Kind == schema.KindInt && c.DataType != "year",
			c.Kind == schema.KindDecimal && c.Precision > c.Scale:
			return nil
		}
	case UUID:
		if c.Kind == schema.KindBinary {
			if c.Length != uuidBytes {
				return fmt.Errorf("uuid needs exactly %d bytes in a binary column, this one has %d", uuidBytes, c.Length)
			}
			return nil
		}
		return needText(minUUID)
	case IP:
		if c.Kind == schema.KindBinary {
			if c.Length != ipv4Bytes && c.Length != ipv6Bytes && (c.DataType == "binary" || c.Length < ipv6Bytes) {
				return fmt.Errorf("ip needs %d or %d bytes in a binary column, this one has %d", ipv4Bytes, ipv6Bytes, c.Length)
			}
			return nil
		}
		return needText(minIP)
	case Null:
		if !c.Nullable {
			return errors.New("null cannot be used, the column is NOT NULL")
		}
		return nil
	case DateShift:
		if d.MaxDays < 1 || d.MaxDays > maxShiftDays {
			return fmt.Errorf("max_days must be from 1 to %d", maxShiftDays)
		}
		if c.Kind == schema.KindTemporal && c.DataType != "time" {
			return nil
		}
	case Fixed:
		return fixedFits(c, d.Value)
	}
	return fmt.Errorf("%s cannot be used on a %s column", d.Action, c.DataType)
}

// aloneInUnique finds a unique index that depends on this column only.
func aloneInUnique(t *schema.Table, col int) (string, bool) {
	for _, idx := range t.Uniques {
		used, other := false, false
		for _, p := range idx.Parts {
			for _, c := range t.ColumnsIn(partSource(t, p)) {
				if c == col {
					used = true
				} else {
					other = true
				}
			}
		}
		if used && !other {
			return idx.Name, true
		}
	}
	return "", false
}

var (
	decimalText = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	timeText    = regexp.MustCompile(`^-?([0-7]?\d?\d|8[0-2]\d|83[0-8]):[0-5]\d:[0-5]\d$`)
)

func fixedFits(c schema.Column, value string) error {
	bad := func(want string) error { return fmt.Errorf("the fixed value must be %s", want) }
	switch c.Kind {
	case schema.KindString:
		if c.Enum != nil {
			for _, v := range c.Enum {
				if v == value {
					return nil
				}
			}
			return bad("one of the enum values")
		}
		if strings.EqualFold(c.DataType, "set") {
			break
		}
		n := utf8.RuneCountInString(value)
		if !strings.HasSuffix(c.DataType, "char") {
			n *= 4 // TEXT lengths are in bytes, and a character has at most 4.
		}
		if !utf8.ValidString(value) || n > c.Length {
			return bad(fmt.Sprintf("valid text that fits %s of length %d", c.DataType, c.Length))
		}
		return nil
	case schema.KindInt:
		n, ok := new(big.Int).SetString(value, 10)
		low := new(big.Int)
		if !c.Unsigned && c.DataType != "year" {
			low.SetUint64(intMax(c)).Neg(low).Sub(low, big.NewInt(1))
		}
		inRange := ok && n.Cmp(low) >= 0 && n.Cmp(new(big.Int).SetUint64(intMax(c))) <= 0
		if inRange && c.DataType == "year" {
			inRange = n.Sign() == 0 || n.Int64() >= 1901
		}
		if !inRange {
			return bad("a whole number in the range of " + c.DataType)
		}
		return nil
	case schema.KindDecimal:
		whole, fraction, _ := strings.Cut(strings.TrimPrefix(value, "-"), ".")
		if !decimalText.MatchString(value) || len(fraction) > c.Scale || len(strings.TrimLeft(whole, "0")) > c.Precision-c.Scale {
			return bad(fmt.Sprintf("a number that fits DECIMAL(%d,%d)", c.Precision, c.Scale))
		}
		return nil
	case schema.KindFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || c.DataType == "float" && math.Abs(f) > math.MaxFloat32 {
			return bad("a number that fits " + c.DataType)
		}
		return nil
	case schema.KindJSON:
		if !json.Valid([]byte(value)) {
			return bad("valid JSON text")
		}
		return nil
	case schema.KindBinary:
		h, ok := strings.CutPrefix(value, "0x")
		if b, err := hex.DecodeString(h); !ok || err != nil || len(b) > c.Length {
			return bad(fmt.Sprintf("hex such as 0x00ff, at most %d bytes", c.Length))
		}
		return nil
	case schema.KindTemporal:
		if c.DataType == "time" {
			if !timeText.MatchString(value) {
				return bad("a time such as 12:30:00")
			}
			return nil
		}
		layout := time.DateTime
		if c.DataType == "date" {
			layout = time.DateOnly
		}
		if at, err := time.Parse(layout, value); err != nil || !inRange(c, at) || strings.Contains(value, ".") {
			return bad("a valid " + c.DataType + " such as " + layout)
		}
		return nil
	}
	return fmt.Errorf("fixed cannot be used on a %s column", c.DataType)
}

// intMax returns the largest value of an integer or BIT column.
func intMax(c schema.Column) uint64 {
	bits := map[string]int{"tinyint": 8, "smallint": 16, "mediumint": 24, "int": 32, "bigint": 64, "bit": c.Length}[c.DataType]
	switch {
	case c.DataType == "year":
		return 2155
	case c.Unsigned || c.Kind == schema.KindBit:
		return math.MaxUint64 >> (64 - bits)
	default:
		return math.MaxInt64 >> (64 - bits)
	}
}
