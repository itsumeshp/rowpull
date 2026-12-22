package leak

import (
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// form says how an original value is looked for.
type form int

const (
	common     form = iota // Too short or too common to say anything.
	uncompared             // A date or a small number, equal by chance too often.
	email
	uuid
	number // Compared by digits, for phones and long numbers.
	phrase // Compared word by word.
	rawBytes
)

// The limits below decide between two mistakes: a missed copy, and a match by
// chance that makes people switch the check off. A value counts only if two
// unrelated rows are unlikely to share it.
const (
	minDigits     = 8  // Shorter numbers are ids, amounts and dates.
	minNameLetter = 5  // "Li Wei". A single name is never enough, half of a team can share it.
	minToken      = 7  // A token such as A123456, with at least minTokenDigits.
	minTokenDigit = 4  //
	minMixed      = 12 // Long tokens need only one digit.
	minWord       = 20 // Longer than any city or status, so it is a secret or a path.
	minAddress    = 10 // Several words with a digit, such as "12 High St".
	minProse      = 25 // Several words without a digit. "United States of America" has 24.
	minJSON       = 60 // Small JSON values are often equal defaults.
	minBytes      = 8
)

var (
	emailShape  = regexp.MustCompile(`^[^\s@<>"]+@[^\s@<>"]+\.[^\s@<>"]+$`)
	numberShape = regexp.MustCompile(`^[+\d\s().\-/]+$`)
	dashedUUID  = regexp.MustCompile(`[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}`)
	plainUUID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	dateShape   = regexp.MustCompile(`^(\d{4}[-/.]\d{1,2}[-/.]\d{1,2}|\d{1,2}[-/.]\d{1,2}[-/.]\d{4})([ T][\d:.+Z-]*)?$`)
)

// placeholders are words of names that no person has. "Admin User" is also the
// name of a role.
var placeholders = strings.Fields("admin administrator user users test tester guest super system demo customer client support team staff " +
	"manager owner account unknown anonymous default sales office example sample name first last full the a n na none null")

// classify decides how to look for an original of a column.
func classify(c schema.Column, a mask.Action, value string) form {
	switch c.Kind {
	case schema.KindInt:
		if digits := onlyDigits(value); len(digits) >= minDigits && !monotone(digits) {
			return number
		}
		return uncompared
	case schema.KindString:
		if c.Enum != nil {
			return common
		}
		return classifyText(a, value)
	case schema.KindJSON:
		if utf8.RuneCountInString(value) >= minJSON {
			return phrase
		}
		return common
	case schema.KindBinary:
		switch {
		case len(value) == 16 && !printable(value):
			return uuid
		case printable(value):
			return classifyText(a, value)
		case len(value) >= minBytes:
			return rawBytes
		}
		return common
	}
	return uncompared
}

func classifyText(a mask.Action, value string) form {
	value = strings.ToLower(strings.TrimSpace(value))
	bare := strings.Trim(value, "{}")
	switch {
	case emailShape.MatchString(value):
		return email
	case plainUUID.MatchString(bare), len(bare) == 36 && dashedUUID.MatchString(bare):
		if monotone(strings.ReplaceAll(bare, "-", "")) {
			return common
		}
		return uuid
	case isDate(value):
		return uncompared
	}
	fields := strings.Fields(value)
	if len(fields) == 1 {
		if ip, err := netip.ParseAddr(value); err == nil {
			if ip.IsLoopback() || ip.IsUnspecified() {
				return common
			}
			return phrase
		}
	}
	digits := onlyDigits(value)
	if a == mask.Phone || numberShape.MatchString(value) {
		if len(digits) < minDigits || monotone(digits) {
			return common
		}
		return number
	}
	letters := 0
	for _, r := range value {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	size := utf8.RuneCountInString(value)
	w := words(value)
	enough := false
	switch {
	case len(w) == 0:
	case a == mask.PersonName && len(fields) > 1:
		enough = letters >= minNameLetter && !allPlaceholders(w)
	case len(fields) == 1:
		enough = size >= minWord || len(digits) > 0 && (size >= minMixed || size >= minToken && len(digits) >= minTokenDigit)
	case len(digits) > 0:
		enough = size >= minAddress && letters >= 4
	default:
		enough = size >= minProse && len(w) >= 3
	}
	if enough {
		return phrase
	}
	return common
}

func isDate(value string) bool {
	if dateShape.MatchString(value) {
		return true
	}
	for _, layout := range []string{"2 January 2006", "January 2, 2006", "2 Jan 2006", "Jan 2, 2006", "January 2006"} {
		if _, err := time.Parse(layout, value); err == nil {
			return true
		}
	}
	return false
}

func onlyDigits(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// monotone reports whether a value has at most two different characters, such
// as 0000000000. People type that to get past a form.
func monotone(s string) bool {
	seen := map[byte]bool{}
	for i := range len(s) {
		seen[s[i]] = true
	}
	return len(seen) <= 2
}

func allPlaceholders(words []string) bool {
	for _, w := range words {
		known := false
		for _, p := range placeholders {
			known = known || p == w
		}
		if !known {
			return false
		}
	}
	return true
}

// printable reports whether binary data is text.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < ' ' && r != '\n' && r != '\r' && r != '\t' || r == 0x7f {
			return false
		}
	}
	return true
}

// words cuts lower case text into runs of letters and digits. Everything else
// separates, so "12, High-Street" and "12 High Street" are equal. Marks belong
// to their letter, or many scripts would fall apart.
func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
}
