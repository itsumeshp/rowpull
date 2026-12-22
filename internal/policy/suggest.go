package policy

import (
	"slices"
	"strings"
	"unicode"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// Added is a decision that Merge has put into the policy.
type Added struct {
	Table, Column string
	Decision      mask.Decision
}

// Merge adds an entry for every stored column that has none. Existing entries
// are never changed, not even wrong ones.
func Merge(s *schema.Schema, p *Policy) []Added {
	groups := s.Groups()
	morphTypes := map[schema.ColumnRef]bool{}
	for _, m := range s.Morphs {
		morphTypes[schema.ColumnRef{Table: m.Table, Col: m.TypeCol}] = true
	}
	before := p.Decisions(s)
	var added []Added
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for i, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			if _, ok := before[ref]; ok || c.Generated {
				continue
			}
			d := mask.Decision{Action: mask.Keep}
			switch {
			case morphTypes[ref]:
			case groups[ref] != nil:
				d = suggestGroup(before, groups[ref])
			default:
				d = suggest(ref)
			}
			p.set(name, c.Name, d)
			added = append(added, Added{name, c.Name, d})
		}
	}
	return added
}

// suggestGroup gives related columns one common decision. If some of them are
// decided already, a new column follows them.
func suggestGroup(before mask.Decisions, group []schema.ColumnRef) mask.Decision {
	review := mask.Decision{Action: mask.Review}
	var found []mask.Decision
	for _, ref := range group {
		if d, ok := before[ref]; ok && d.Action != mask.Review && !slices.Contains(found, d) {
			found = append(found, d)
		}
	}
	d := mask.Decision{Action: mask.Keep}
	switch {
	case len(found) > 1:
		return review
	case len(found) == 1:
		d = found[0]
	default:
		emails := 0
		for _, ref := range group {
			switch keyTopicOf(ref) {
			case "":
			case "unsure":
				return review
			case "email":
				emails++
				d.Action = mask.Hash
			default:
				d.Action = mask.Hash
			}
		}
		if emails == len(group) {
			d.Action = mask.Email
		}
	}
	all := mask.Decisions{}
	for _, ref := range group {
		all[ref] = d
		if mask.Compatible(ref.Table, ref.Col, d) != nil {
			return review
		}
	}
	if checkGroup(all, group) != nil {
		return review
	}
	return d
}

// suggest proposes a decision for a column without relations. It proposes keep
// only for structurally safe columns, and review whenever it is not sure.
func suggest(ref schema.ColumnRef) mask.Decision {
	t, c := ref.Table, ref.Column()
	var tries []mask.Action
	topic := topicOf(ref)
	if slices.Contains(t.Key, ref.Col) {
		topic = keyTopicOf(ref)
	}
	switch topic {
	case "":
		if structurallySafe(t, ref.Col) {
			tries = []mask.Action{mask.Keep}
		}
	case "email":
		tries = []mask.Action{mask.Email, mask.Hash}
	case "phone":
		tries = []mask.Action{mask.Phone, mask.Hash}
	case "person":
		tries = []mask.Action{mask.PersonName}
	case "address":
		tries = []mask.Action{mask.StreetAddress, mask.Redact}
	case "birth":
		tries = []mask.Action{mask.DateShift}
	case "secret", "text":
		tries = []mask.Action{mask.Redact, mask.Hash}
	case "identifier":
		tries = []mask.Action{mask.Hash}
	}
	for _, a := range tries {
		d := mask.Decision{Action: a}
		if a == mask.DateShift {
			d.MaxDays = mask.DefaultShiftDays
		}
		if a == mask.Hash && !worthHashing(topic, c) {
			continue
		}
		if mask.Compatible(t, ref.Col, d) == nil {
			return d
		}
	}
	return mask.Decision{Action: mask.Review}
}

// worthHashing rejects columns so small that most values would look alike, and
// numbers that only mention a sensitive word, such as is_phone_verified.
func worthHashing(topic string, c schema.Column) bool {
	switch c.Kind {
	case schema.KindInt, schema.KindDecimal, schema.KindBit:
		return (topic == "phone" || topic == "identifier") && slices.Contains([]string{"int", "bigint", "decimal"}, c.DataType)
	}
	return c.Length >= 8
}

func structurallySafe(t *schema.Table, col int) bool {
	c := t.Columns[col]
	if slices.Contains(t.Key, col) && c.Kind != schema.KindTemporal {
		return true
	}
	switch c.Kind {
	case schema.KindInt, schema.KindDecimal, schema.KindFloat, schema.KindBit:
		return true
	}
	return c.Enum != nil
}

// topic words, checked in order. A phrase matches consecutive words of the
// column name, so "phone" matches work_phone but not phoneme.
var topics = []struct {
	topic   string
	phrases string
}{
	{"email", "email, e mail, mail"},
	{"identifier", "ip, ips, ipv4, ipv6, mac address, mac, device id, imei, user agent"},
	{"secret", "password, passwd, pwd, passcode, secret, token, api key, private key, access key, otp, pin, cvv, cvc, " +
		"session, cookie, signature, salt, hash, recovery code, recovery codes, credential, credentials, auth"},
	{"phone", "phone, telephone, tel, mobile, cell, cellphone, msisdn, whatsapp, fax"},
	{"birth", "dob, birth, birthday, birthdate"},
	{"identifier", "ssn, social security, passport, national id, aadhaar, aadhar, pan, tax id, tin, vat id, vat number, gstin, " +
		"iban, bic, swift, account no, account number, bank account, routing number, card, card number, license, licence, " +
		"username, user name, login, handle, external id"},
	{"person", "first name, last name, middle name, full name, given name, family name, maiden name, surname, firstname, " +
		"lastname, fullname, nickname, contact name, customer name, client name, recipient, recipient name, billing name, " +
		"shipping name, cardholder, holder name, contact person, father name, mother name, spouse name, guardian name"},
	{"address", "address, addr, street, line1, line2, line 1, line 2, address1, address2"},
	{"text", "body, message, comment, comments, note, notes, remark, remarks, bio, biography, feedback, about"},
	// Known to be sensitive, but no mask is clearly right.
	{"unsure", "city, town, zip, zipcode, postcode, postal code, postal, pincode, lat, lng, lon, latitude, longitude, location, geo, " +
		"gender, sex, age, religion, caste, race, ethnicity, nationality, marital status, diagnosis, health, medical, blood, " +
		"disability, salary, wage, income, weight, height, political, orientation, number, num, no, code, ref, reference, identifier"},
}

var people = strings.Fields("user users customer customers employee employees person people contact contacts patient patients " +
	"member members student students staff author authors admin admins client clients guest guests lead leads driver drivers " +
	"recipient recipients teacher teachers doctor doctors applicant applicants candidate candidates subscriber subscribers " +
	"participant participants")

// topicOf says why a column name looks sensitive, or returns "".
func topicOf(ref schema.ColumnRef) string {
	c := ref.Column()
	words := splitWords(c.Name)
	padded := " " + strings.Join(words, " ") + " "
	for _, group := range topics {
		for _, phrase := range strings.Split(group.phrases, ", ") {
			if !strings.Contains(padded, " "+phrase+" ") {
				continue
			}
			if c.Enum != nil && isReferenceWord(phrase) {
				continue // "code" says nothing bad about an enum.
			}
			return group.topic
		}
	}
	if len(words) == 1 && words[0] == "name" {
		table := splitWords(ref.Table.Name)
		if len(table) > 0 && slices.Contains(people, table[len(table)-1]) {
			return "person"
		}
		return "unsure"
	}
	return ""
}

// keyTopicOf is topicOf for keys and for columns with relations. There, words
// such as "code" are normal, and address_id is the number of an address and not
// an address. National_id and the like are still sensitive.
func keyTopicOf(ref schema.ColumnRef) string {
	c := ref.Column()
	words := splitWords(c.Name)
	padded := " " + strings.Join(words, " ") + " "
	isID := len(words) > 0 && slices.Contains([]string{"id", "uuid", "guid", "ulid"}, words[len(words)-1])
	for _, group := range topics {
		for _, phrase := range strings.Split(group.phrases, ", ") {
			if strings.Contains(padded, " "+phrase+" ") && !isReferenceWord(phrase) && (!isID || strings.HasSuffix(phrase, " id")) {
				return group.topic
			}
		}
	}
	// The text key of a session or token table is the secret itself.
	table := splitWords(ref.Table.Name)
	isText := c.Kind == schema.KindString || c.Kind == schema.KindBinary
	if isText && len(table) > 0 && slices.Contains([]string{"session", "sessions", "token", "tokens"}, table[len(table)-1]) {
		return "secret"
	}
	return ""
}

func isReferenceWord(phrase string) bool {
	return slices.Contains([]string{"number", "num", "no", "code", "ref", "reference", "identifier"}, phrase)
}

// splitWords cuts snake_case, kebab-case and camelCase names into lower case
// words.
func splitWords(name string) []string {
	var b strings.Builder
	runes := []rune(name)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteByte(' ')
			continue
		}
		startsWord := i > 0 && unicode.IsUpper(r) &&
			(unicode.IsLower(runes[i-1]) || i+1 < len(runes) && unicode.IsUpper(runes[i-1]) && unicode.IsLower(runes[i+1]))
		if startsWord {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.Fields(b.String())
}
