package leak

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// index holds the originals by form. A written value is cut into the same forms
// and looked up, so the cost does not grow with the number of pairs.
type index struct {
	exact   map[form]map[string][]int // Normalised value to the sources. For a UUID its 16 bytes.
	numbers map[string][]digitNeedle  // By the last minDigits digits.
	phrases map[string][]wordNeedle   // By the first keyWords words.
	starts  map[string]uint8          // First word to the possible key lengths, as bits.
}

type digitNeedle struct {
	digits  string
	prefix  bool // The number can start with a country code.
	sources []int
}

type wordNeedle struct {
	words   []string
	sources []int
}

const (
	keyWords  = 4
	separator = "\x00"
	// A country code has up to three digits.
	maxCountryCode = 3
	// A longer number in front of the digits is another number.
	maxExtraDigits = 4
	maxNesting     = 8
)

func newIndex() *index {
	return &index{
		exact:   map[form]map[string][]int{email: {}, uuid: {}, rawBytes: {}},
		numbers: map[string][]digitNeedle{}, phrases: map[string][]wordNeedle{}, starts: map[string]uint8{},
	}
}

func addSource(list []int, source int) []int {
	if slices.Contains(list, source) {
		return list
	}
	return append(list, source)
}

func (x *index) add(f form, value string, source int) {
	switch f {
	case email:
		value = strings.ToLower(strings.TrimSpace(value))
		x.exact[email][value] = addSource(x.exact[email][value], source)
	case uuid:
		if len(value) != 16 {
			value = uuidBytes(strings.Trim(strings.TrimSpace(value), "{}"))
		}
		x.exact[uuid][value] = addSource(x.exact[uuid][value], source)
	case rawBytes:
		x.exact[rawBytes][value] = addSource(x.exact[rawBytes][value], source)
		x.add(phrase, hex.EncodeToString([]byte(value)), source)
	case number:
		digits := onlyDigits(value)
		trimmed := strings.TrimLeft(digits, "0")
		if len(trimmed) < minDigits {
			trimmed = digits
		}
		prefix := strings.HasPrefix(strings.TrimSpace(value), "+") || strings.HasPrefix(digits, "00") || len(trimmed) > 10
		key := trimmed[len(trimmed)-minDigits:]
		for i, n := range x.numbers[key] {
			if n.digits == trimmed && n.prefix == prefix {
				x.numbers[key][i].sources = addSource(n.sources, source)
				return
			}
		}
		x.numbers[key] = append(x.numbers[key], digitNeedle{trimmed, prefix, []int{source}})
	case phrase:
		w := words(strings.ToLower(value))
		if len(w) == 0 {
			return
		}
		k := min(keyWords, len(w))
		key := strings.Join(w[:k], separator)
		for i, n := range x.phrases[key] {
			if slices.Equal(n.words, w) {
				x.phrases[key][i].sources = addSource(n.sources, source)
				return
			}
		}
		x.phrases[key] = append(x.phrases[key], wordNeedle{w, []int{source}})
		x.starts[w[0]] |= 1 << k
	}
}

// uuidBytes returns the 16 bytes of a UUID, or "" for another text.
func uuidBytes(text string) string {
	b, err := hex.DecodeString(strings.ReplaceAll(text, "-", ""))
	if err != nil {
		return ""
	}
	return string(b)
}

// search collects the sources of all originals in one written value.
func (x *index) search(kind schema.Kind, value string, hits map[int]bool) {
	if kind == schema.KindBinary || kind == schema.KindGeometry {
		x.lookup(rawBytes, value, hits)
		if len(x.exact[uuid]) > 0 {
			for i := 0; i+16 <= len(value); i++ {
				x.lookup(uuid, value[i:i+16], hits)
			}
		}
	}
	x.text(value, 0, hits)
}

func (x *index) lookup(f form, key string, hits map[int]bool) {
	for _, s := range x.exact[f][key] {
		hits[s] = true
	}
}

// text searches a text as it is, and once more behind each layer of JSON.
func (x *index) text(value string, depth int, hits map[int]bool) {
	lower := strings.ToLower(value)
	x.emails(lower, hits)
	x.digits(lower, hits)
	if len(x.exact[uuid]) > 0 {
		for _, m := range dashedUUID.FindAllString(lower, -1) {
			x.lookup(uuid, uuidBytes(m), hits)
		}
	}
	w := words(lower)
	for i, first := range w {
		if len(first) == 32 && len(x.exact[uuid]) > 0 {
			x.lookup(uuid, uuidBytes(first), hits)
		}
		lengths := x.starts[first]
		for k := 1; lengths != 0 && k <= keyWords && i+k <= len(w); k++ {
			if lengths&(1<<k) == 0 {
				continue
			}
			for _, n := range x.phrases[strings.Join(w[i:i+k], separator)] {
				if i+len(n.words) <= len(w) && slices.Equal(n.words, w[i:i+len(n.words)]) {
					for _, s := range n.sources {
						hits[s] = true
					}
				}
			}
		}
	}

	if depth >= maxNesting {
		return
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || !strings.ContainsRune(`{["`, rune(trimmed[0])) {
		return
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var root any
	if dec.Decode(&root) == nil {
		x.walk(root, depth+1, hits)
	}
}

func (x *index) walk(v any, depth int, hits map[int]bool) {
	switch v := v.(type) {
	case string:
		x.text(v, depth, hits)
	case []any:
		for _, e := range v {
			x.walk(e, depth, hits)
		}
	case map[string]any:
		for k, e := range v {
			x.text(k, depth, hits)
			x.walk(e, depth, hits)
		}
	}
	// Numbers, true and null look the same with and without JSON.
}

// emails finds whole addresses, so ann@x.test is not found in joann@x.test.
func (x *index) emails(s string, hits map[int]bool) {
	if len(x.exact[email]) == 0 {
		return
	}
	isLocal := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("!#$%&'*+-/=?^_`{|}~.", r)
	}
	isDomain := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '.' }
	for at := 0; at < len(s); at++ {
		if s[at] != '@' {
			continue
		}
		start, end := at, at+1
		for start > 0 {
			r, n := utf8.DecodeLastRuneInString(s[:start])
			if !isLocal(r) {
				break
			}
			start -= n
		}
		for end < len(s) {
			r, n := utf8.DecodeRuneInString(s[end:])
			if !isDomain(r) {
				break
			}
			end += n
		}
		domain := strings.TrimRight(s[at:end], ".-")
		local := s[start:at]
		x.lookup(email, local+domain, hits)
		// Characters such as / = ' and { are legal in an address, but in practice
		// they come from a URL or from quotes around it.
		for i, r := range local {
			if strings.ContainsRune("!#$%&'*/=?^`{|}~", r) {
				x.lookup(email, local[i+utf8.RuneLen(r):]+domain, hits)
			}
		}
	}
}

// digits finds numbers that are written with other prefixes and separators.
func (x *index) digits(s string, hits map[int]bool) {
	if len(x.numbers) == 0 {
		return
	}
	var run []byte  // The digits of a number, without separators.
	groupStart := 0 // Where the current group of digits starts in run.
	gap := 0        // Separators since the last digit.
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= '0' && b <= '9' {
			if gap > 0 {
				groupStart = len(run)
			}
			gap = 0
			run = append(run, b)
			if i+1 == len(s) || s[i+1] < '0' || s[i+1] > '9' {
				if r, _ := utf8.DecodeRuneInString(s[i+1:]); i+1 == len(s) || !unicode.IsLetter(r) {
					x.number(run, groupStart, hits)
				}
			}
			continue
		}
		// A dash or space outside ASCII has two or three bytes.
		if gap++; gap > 3 || b < utf8.RuneSelf && !strings.ContainsRune(" -().+/", rune(b)) {
			run, groupStart, gap = run[:0], 0, 0
		}
	}
}

// number compares the digits up to the end of a group with the originals.
func (x *index) number(run []byte, groupStart int, hits map[int]bool) {
	if len(run) < minDigits {
		return
	}
	for _, n := range x.numbers[string(run[len(run)-minDigits:])] {
		same := minDigits
		for same < len(n.digits) && same < len(run) && n.digits[len(n.digits)-1-same] == run[len(run)-1-same] {
			same++
		}
		start := len(run) - same // Where the common digits start.
		match := false
		switch {
		case same == len(n.digits):
			// The whole original is there. Digits glued to its front may be a
			// country code, but not more.
			match = start-groupStart <= maxExtraDigits
		case n.prefix && len(n.digits)-same <= maxCountryCode:
			// Only the country code is missing, or a zero stands in its place.
			match = start == 0 || start == groupStart || run[start-1] == '0'
		}
		if match {
			for _, s := range n.sources {
				hits[s] = true
			}
		}
	}
}
