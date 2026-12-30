package leak

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// kind is a sort of personal data that can be told from the value alone, so the name
// of the column does not matter. Names and addresses of people are not among them.
type kind int

const (
	emailKind kind = iota
	cardKind
	ibanKind
	aadhaarKind
	panKind
	upiKind
	phoneKind // Never more than a guess.
	kinds     // How many there are.
)

var kindNames = [kinds]string{"an email address", "a card number", "an IBAN", "an Aadhaar number", "a PAN", "a UPI id", "a phone number"}

var (
	mailLike = regexp.MustCompile(`[\pL\pN._%+\-]+@(?:[\pL\pN](?:[\pL\pN\-]*[\pL\pN])?\.)+\pL{2,}`)
	upiLike  = regexp.MustCompile(`[A-Za-z0-9._\-]{2,}@([A-Za-z]+)`)
	// The host of a repository, as in git@host.co:team/app.
	repoPath  = regexp.MustCompile(`^:[\w.~\-]+/\w`)
	panLike   = regexp.MustCompile(`(?i)\b[A-Z]{3}[ABCFGHJLPT][A-Z][0-9]{4}[A-Z]\b`)
	ibanStart = regexp.MustCompile(`\b[A-Za-z]{2}[0-9]{2}`)
	anyUUID   = regexp.MustCompile(`(?i)[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}`)
	// Digits in groups, with one space or dash in between.
	digitGroups = regexp.MustCompile(`[0-9]+(?:[ \-][0-9]+)*`)
	dateNumber  = regexp.MustCompile(`^(?:19|20)[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])`)
	// With a plus and a country code, a number can be written in many ways.
	plusPhone = regexp.MustCompile(`\+[1-9][0-9]{0,2}[ \-.]?(?:\(?[0-9]{1,5}\)?[ \-.]?){2,5}`)
)

// ibanLengths has the fixed length of an IBAN in each country.
var ibanLengths = map[string]int{"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29, "BY": 28,
	"CH": 21, "CR": 22, "CY": 28, "CZ": 24, "DE": 22, "DK": 18, "DO": 28, "EE": 20, "EG": 29, "ES": 24, "FI": 18, "FO": 18, "FR": 27, "GB": 22,
	"GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28, "HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27, "JO": 30, "KW": 30,
	"KZ": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "LY": 25, "MC": 27, "MD": 24, "ME": 22, "MK": 19, "MR": 27, "MT": 31,
	"MU": 30, "NL": 18, "NO": 15, "PK": 24, "PL": 28, "PS": 29, "PT": 25, "QA": 29, "RO": 24, "RS": 22, "SA": 24, "SC": 31, "SE": 24, "SI": 19,
	"SK": 24, "SM": 27, "ST": 25, "SV": 28, "TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20}

// fileEndings look like the end of a domain in names such as icon@2x.png.
var fileEndings = strings.Fields("png jpg jpeg gif webp svg avif ico css js")

// upiHandles are the banks and apps behind the @ of a UPI id. Without them every
// mention of somebody would look like one.
var upiHandles = strings.Fields("okaxis okhdfcbank okicici oksbi ybl ibl axl paytm ptaxis pthdfc ptsbi ptyes upi apl yapl rapl " +
	"axisbank hdfcbank icici sbi kotak kotakbank waaxis wahdfcbank waicici wasbi fbl federal idfcbank idfcfirst airtel freecharge " +
	"jupiteraxis ikwik indus barodampay pnb cnrb yesbank slice superyes timecosmos fam naviaxis postbank unionbank")

// Shape is a kept column whose values look personal.
type Shape struct {
	Column schema.ColumnRef
	Kinds  []ShapeKind
	// Allowed says that the policy accepts hidden values in the column, but nobody has
	// said anything about personal ones.
	Allowed bool
}

// ShapeKind is one sort of personal data in a column.
type ShapeKind struct {
	Name string
	Rows int
	// Clear says that the format or a check digit leaves little doubt. A number that is
	// only as long as a phone number is not clear.
	Clear bool
}

// Clear reports whether at least one kind is more than a guess.
func (s Shape) Clear() bool {
	return slices.ContainsFunc(s.Kinds, func(k ShapeKind) bool { return k.Clear })
}

// Shapes looks for personal data in the kept columns, whatever their names are.
// Columns whose personal values a person has accepted are left out. It never returns a value.
func Shapes(written *slice.Result, decisions mask.Decisions) []Shape {
	var out []Shape
	for _, tr := range written.Tables {
		for col, c := range tr.Table.Columns {
			ref := schema.ColumnRef{Table: tr.Table, Col: col}
			d := decisions[ref]
			if c.Generated || d.Action != mask.Keep || d.Personal || !hasRoom(c) {
				continue
			}
			if found := shapeOf(c, col, tr.Rows); len(found) > 0 {
				out = append(out, Shape{Column: ref, Kinds: found, Allowed: d.AllowLeftovers})
			}
		}
	}
	slices.SortFunc(out, func(a, b Shape) int { return strings.Compare(a.Column.String(), b.Column.String()) })
	return out
}

// hasRoom leaves out types that cannot hold such data, and lists that the schema knows.
func hasRoom(c schema.Column) bool {
	switch c.Kind {
	case schema.KindString, schema.KindJSON, schema.KindInt, schema.KindDecimal, schema.KindBinary:
		return c.Enum == nil && !strings.EqualFold(c.DataType, "set")
	}
	return false
}

func shapeOf(c schema.Column, col int, rows []schema.Row) []ShapeKind {
	s := scan{}
	var sure, maybe, either [kinds]int // Numbers of rows.
	filled := 0
	for _, row := range rows {
		v := row[col]
		if !v.Valid || v.Data == "" || c.Kind == schema.KindBinary && !printable(v.Data) {
			continue
		}
		filled++
		s.sure, s.maybe = [kinds]bool{}, [kinds]bool{}
		s.text(v.Data, 0)
		for k := range kinds {
			if s.sure[k] {
				sure[k]++
			}
			if s.maybe[k] {
				maybe[k]++
			}
			if s.sure[k] || s.maybe[k] {
				either[k]++
			}
		}
	}
	var out []ShapeKind
	for k := range kinds {
		rows, clear := sure[k], sure[k] > 0
		switch {
		case maybe[k] == 0:
		case k == phoneKind: // A few long numbers among other values are no phone numbers.
			if maybe[k]*2 > filled {
				rows = either[k]
			}
		default:
			switch likely, certain := s.judge(k); {
			case certain:
				rows, clear = either[k], true
			case likely:
				rows = either[k]
			}
		}
		if rows > 0 {
			out = append(out, ShapeKind{Name: kindNames[k], Rows: rows, Clear: clear})
		}
	}
	return out
}

// scan collects what the values of one column look like.
type scan struct {
	sure, maybe [kinds]bool // In the current value.
	// The different plain numbers that could be of a kind, and whether the check digit is right.
	tried [kinds]map[string]bool
}

// judge says what the plain numbers of a column are. One in ten has a correct check digit
// by chance, so what counts is how many of the similar numbers have one.
func (s *scan) judge(k kind) (likely, certain bool) {
	right := 0
	for _, ok := range s.tried[k] {
		if ok {
			right++
		}
	}
	half := right*2 >= len(s.tried[k])
	// Phone numbers of many countries are as long as an Aadhaar number. So one alone is a guess.
	return right*5 > len(s.tried[k]), half && (k != aadhaarKind || right > 1)
}

// text looks at a text, or at every text and number inside of JSON.
func (s *scan) text(value string, depth int) {
	if t := strings.TrimSpace(value); depth < maxNesting && t != "" && strings.ContainsRune(`{["`, rune(t[0])) {
		dec := json.NewDecoder(strings.NewReader(t))
		dec.UseNumber()
		var root any
		if dec.Decode(&root) == nil && !dec.More() {
			s.walk(root, depth+1)
			return
		}
	}
	if strings.Contains(value, "@") {
		s.addresses(value)
	}
	if strings.ContainsAny(value, "0123456789") {
		s.numbers(value)
	}
}

func (s *scan) walk(v any, depth int) {
	switch v := v.(type) {
	case string:
		s.text(v, depth)
	case json.Number:
		s.numbers(v.String())
	case []any:
		for _, e := range v {
			s.walk(e, depth)
		}
	case map[string]any:
		for k, e := range v {
			s.text(k, depth)
			s.walk(e, depth)
		}
	}
}

func (s *scan) addresses(value string) {
	for _, at := range mailLike.FindAllStringIndex(value, -1) {
		m := value[at[0]:at[1]]
		if !reserved(strings.ToLower(m[strings.LastIndex(m, "@")+1:])) && !login(value[:at[0]], value[at[1]:]) {
			s.sure[emailKind] = true
		}
	}
	for _, at := range upiLike.FindAllStringSubmatchIndex(value, -1) {
		if end := at[1]; end < len(value) && (wordByte(value[end]) || value[end] == '-' ||
			value[end] == '.' && end+1 < len(value) && wordByte(value[end+1])) {
			continue // The domain of an email address goes on.
		}
		if slices.Contains(upiHandles, strings.ToLower(value[at[2]:at[3]])) {
			s.sure[upiKind] = true
		}
	}
}

// login recognises the user of a server, as in https://root@host.co and git@host.co:team/app.
func login(before, after string) bool {
	if repoPath.MatchString(after) {
		return true
	}
	at := strings.LastIndex(before, "://")
	return at >= 0 && !strings.ContainsAny(before[at+3:], "/?# \t\r\n")
}

// reserved recognises domains that nobody can own, and names of files.
func reserved(domain string) bool {
	labels := strings.Split(domain, ".")
	last := labels[len(labels)-1]
	if slices.Contains([]string{"test", "example", "invalid", "localhost"}, last) || slices.Contains(fileEndings, last) {
		return true
	}
	return labels[len(labels)-2] == "example" && slices.Contains([]string{"com", "net", "org"}, last)
}

func (s *scan) numbers(value string) {
	// The patterns are slow, so they only run if there is something to find.
	codes, longRun := glance(value)
	if codes {
		s.sure[panKind] = s.sure[panKind] || panLike.MatchString(value)
		for _, at := range ibanStart.FindAllStringIndex(value, -1) {
			s.sure[ibanKind] = s.sure[ibanKind] || ibanAt(value[at[0]:])
		}
	}
	if strings.Contains(value, "+") {
		for _, at := range plusPhone.FindAllStringIndex(value, -1) {
			end := at[0] + len(strings.TrimRight(value[at[0]:at[1]], " -."))
			if n := len(onlyDigits(value[at[0]:end])); n >= 10 && n <= 15 && startsFree(value, at[0]) && endsFree(value, end) {
				s.maybe[phoneKind] = true
			}
		}
	}
	if !longRun {
		return
	}
	if strings.Contains(value, "-") {
		value = anyUUID.ReplaceAllString(value, "x")
	}
	for _, at := range digitGroups.FindAllStringIndex(value, -1) {
		groups := strings.FieldsFunc(value[at[0]:at[1]], func(r rune) bool { return r == ' ' || r == '-' })
		// Only the outer groups can be a part of something else.
		if !startsFree(value, at[0]) {
			groups = groups[1:]
		}
		if len(groups) > 0 && !endsFree(value, at[1]) {
			groups = groups[:len(groups)-1]
		}
		s.grouped(groups)
		for _, digits := range groups {
			s.plain(digits)
		}
	}
}

// grouped finds numbers that are written as on a card. The groups in front of them and
// behind them can be something else, such as a date.
func (s *scan) grouped(groups []string) {
	fits := func(at int, lengths ...int) (string, bool) {
		if at+len(lengths) > len(groups) {
			return "", false
		}
		for i, n := range lengths {
			if len(groups[at+i]) != n {
				return "", false
			}
		}
		digits := strings.Join(groups[at:at+len(lengths)], "")
		return digits, !monotone(digits)
	}
	card := false // Also one with a wrong check digit. Three of its groups are no Aadhaar number.
	for at := range groups {
		for _, lengths := range [][]int{{4, 4, 4, 4}, {4, 6, 5}, {4, 6, 4}} {
			if digits, ok := fits(at, lengths...); ok && cardNumber(digits) {
				card = card || len(groups) == len(lengths)
				if luhn(digits) {
					s.sure[cardKind], card = true, true
				}
			}
		}
	}
	for at := 0; at < len(groups) && !card; at++ {
		if digits, ok := fits(at, 4, 4, 4); ok && digits[0] >= '2' && verhoeff(digits) {
			s.sure[aadhaarKind] = true
		}
	}
}

func (s *scan) plain(digits string) {
	if len(digits) < 10 || monotone(digits) || dateNumber.MatchString(digits) {
		return // Such as 0000000000, which gets people past a form, or 2024050112.
	}
	if cardNumber(digits) {
		s.check(cardKind, digits, luhn(digits))
	}
	// With the country code of India, a mobile number is as long as an Aadhaar number.
	if len(digits) == 12 && digits[0] >= '2' && !(digits[:2] == "91" && digits[2] >= '6') {
		s.check(aadhaarKind, digits, verhoeff(digits))
	}
	if phoneNumber(digits) {
		s.maybe[phoneKind] = true
	}
}

// glance reports whether a letter stands before a digit, as in a PAN and an IBAN,
// and whether there are 10 digits with nothing but single spaces and dashes in between.
func glance(value string) (codes, longRun bool) {
	digits := 0
	for i := range len(value) {
		b := value[i]
		if b >= '0' && b <= '9' {
			codes = codes || i > 0 && value[i-1] >= 'A' && !(value[i-1] > 'Z' && value[i-1] < 'a') && value[i-1] <= 'z'
			digits++
			longRun = longRun || digits >= 10
		} else if b != ' ' && b != '-' || i > 0 && value[i-1] == b {
			digits = 0
		}
	}
	return codes, longRun
}

func (s *scan) check(k kind, digits string, right bool) {
	if s.tried[k] == nil {
		s.tried[k] = map[string]bool{}
	}
	s.tried[k][digits] = right
	s.maybe[k] = s.maybe[k] || right
}

func wordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_'
}

// startsFree rejects digits that are the end of something longer, such as a path, a
// checksum or the cents of an amount.
func startsFree(s string, at int) bool {
	if at == 0 {
		return true
	}
	switch b := s[at-1]; b {
	case '.', '+':
		return false
	case '-':
		return at > 1 && !wordByte(s[at-2])
	case '/': // Two numbers can stand next to each other, but not two short parts of a path.
		digits := 0
		for i := at - 2; i >= 0 && s[i] >= '0' && s[i] <= '9'; i-- {
			digits++
		}
		return digits >= 10
	default:
		return !wordByte(b)
	}
}

func endsFree(s string, end int) bool {
	if end == len(s) {
		return true
	}
	if s[end] == '.' {
		return end+1 == len(s) || !wordByte(s[end+1]) // The end of a sentence.
	}
	return !wordByte(s[end])
}

// cardNumber recognises the first digits and the length that card companies use.
func cardNumber(d string) bool {
	between := func(from, to string) bool { return d[:len(from)] >= from && d[:len(to)] <= to }
	switch len(d) {
	case 19:
		return d[0] == '4'
	case 14:
		return between("300", "305") || between("36", "36") || between("38", "39")
	case 15:
		return between("34", "34") || between("37", "37")
	case 16:
		return d[0] == '4' || between("51", "55") || between("2221", "2720") || between("6011", "6011") || between("64", "65") ||
			between("60", "60") || between("81", "82") || between("508", "508") || between("3528", "3589")
	}
	return false
}

// phoneNumber recognises digits that are as long as a phone number, and are neither a
// Unix time nor the bar code of a product.
func phoneNumber(d string) bool {
	switch len(d) {
	case 10:
		return d[0] >= '2'
	case 11:
		return d[0] >= '2' || d[1] >= '2' // 1 is North America, 0 stands before an area code.
	case 12:
		return d[0] >= '2'
	case 13:
		return d[0] >= '2' && !barcode(d)
	}
	return false
}

func barcode(d string) bool {
	sum := 0
	for i := range len(d) {
		weight := 1
		if (len(d)-1-i)%2 == 1 {
			weight = 3
		}
		sum += int(d[i]-'0') * weight
	}
	return sum%10 == 0
}

func luhn(d string) bool {
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

// ibanAt reports whether a text starts with a valid IBAN, with or without spaces.
func ibanAt(s string) bool {
	length := ibanLengths[strings.ToUpper(s[:2])]
	if length == 0 {
		return false
	}
	code := make([]byte, 0, length)
	i := 0
	for ; i < len(s) && len(code) < length; i++ {
		switch b := s[i]; {
		case b >= 'a' && b <= 'z':
			code = append(code, b-'a'+'A')
		case b >= '0' && b <= '9' || b >= 'A' && b <= 'Z':
			code = append(code, b)
		case b == ' ' && s[i-1] != ' ':
		default:
			return false
		}
	}
	if len(code) < length || i < len(s) && wordByte(s[i]) {
		return false
	}
	rest := 0
	for _, b := range append(slices.Clone(code[4:]), code[:4]...) {
		if b >= 'A' {
			rest = (rest*100 + int(b-'A') + 10) % 97
		} else {
			rest = (rest*10 + int(b-'0')) % 97
		}
	}
	return rest == 1
}

// The tables of the Verhoeff algorithm, which gives an Aadhaar number its last digit.
var (
	verhoeffMultiply = [10]string{"0123456789", "1234067895", "2340178956", "3401289567", "4012395678",
		"5987604321", "6598710432", "7659821043", "8765932104", "9876543210"}
	verhoeffPermute = [8]string{"0123456789", "1576283094", "5803796142", "8916043527", "9453126870", "4286573901", "2793806415", "7046913258"}
)

func verhoeff(d string) bool {
	check := byte('0')
	for i := range len(d) {
		check = verhoeffMultiply[check-'0'][verhoeffPermute[i%8][d[len(d)-1-i]-'0']-'0']
	}
	return check == '0'
}
