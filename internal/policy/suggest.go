package policy

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// Added is something that Merge has put into the policy.
type Added struct {
	Table, Column string // Table is empty for a rule. Column is empty for a table that only needs rules.
	Decision      mask.Decision
	Columns       int      // The number of columns that made a rule worth it.
	ByRule        []string // For a new table, the columns that a rule with a final decision covers.
}

func (a Added) String() string {
	switch {
	case a.Table == "":
		return fmt.Sprintf("rule %s: %s, one decision for %d columns", a.Column, a.Decision.Action, a.Columns)
	case a.Column == "":
		if len(a.ByRule) == 0 {
			return "table " + a.Table + ": all columns wait for a rule"
		}
		return "table " + a.Table + ": decided by rules, check that they fit: " + strings.Join(a.ByRule, ", ")
	}
	return fmt.Sprintf("%s.%s: %s", a.Table, a.Column, a.Decision.Action)
}

// Merge adds what is missing. Every stored column ends up with an entry or with a
// rule. A name that is undecided in several tables gets one rule with review
// instead of many entries. Existing entries and rules are never changed, not even
// wrong ones.
func Merge(s *schema.Schema, p *Policy) []Added { return MergeTables(s, p, nil) }

// MergeTables is Merge for the given tables and those that the policy lists
// already. The others stay out of the policy, so they block. With nil it takes
// all tables.
func MergeTables(s *schema.Schema, p *Policy, only []string) []Added {
	var added []Added
	// What a rule covers now decides which type it stands for. Without this, many
	// new tables could turn a rule for dates into a rule for text.
	resolved := p.resolve(s)
	stands := map[string]string{}
	for ref, o := range resolved {
		if o.rule && o.decided {
			stands[ref.Column().Name] = Family(ref.Column())
		}
	}
	sug := newSuggester(s, decisionsOf(resolved))
	var fresh []string // Tables that the policy did not list.
	for _, name := range s.TableNames() {
		if _, ok := p.Tables[name]; ok || only != nil && !slices.Contains(only, name) {
			continue
		}
		p.Tables[name] = map[string]mask.Decision{}
		fresh = append(fresh, name)
		for i, c := range s.Tables[name].Columns {
			ref := schema.ColumnRef{Table: s.Tables[name], Col: i}
			f, ok := stands[c.Name]
			turns := ok && p.Columns[c.Name].Action == mask.Keep && f != Family(c)
			if !c.Generated && (turns || p.hasRule(c.Name) && mask.Compatible(ref.Table, i, p.Columns[c.Name]) != nil) {
				d := sug.suggest(ref)
				p.set(name, c.Name, d)
				added = append(added, Added{Table: name, Column: c.Name, Decision: d})
			}
		}
	}
	resolved = p.resolve(s)
	sug.before = decisionsOf(resolved)
	undecided := map[string][]schema.ColumnRef{}
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		if _, listed := p.Tables[name]; !listed {
			continue
		}
		for i, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			if c.Generated || resolved[ref].decided {
				continue
			}
			d := sug.suggest(ref)
			// Related columns are decided as a group, and that needs entries.
			if d.Action == mask.Review && sug.groups[ref] == nil && !p.hasRule(c.Name) {
				undecided[c.Name] = append(undecided[c.Name], ref)
				continue
			}
			p.set(name, c.Name, d)
			added = append(added, Added{Table: name, Column: c.Name, Decision: d})
		}
	}
	review := mask.Decision{Action: mask.Review}
	for _, column := range sortedKeys(undecided) {
		refs := undecided[column]
		common, clear := commonFamily(refs)
		var ruled int
		for _, ref := range refs {
			if clear && Family(ref.Column()) == common {
				ruled++
			}
		}
		for _, ref := range refs {
			if ruled < 2 || Family(ref.Column()) != common {
				p.set(ref.Table.Name, column, review)
				added = append(added, Added{Table: ref.Table.Name, Column: column, Decision: review})
			}
		}
		if ruled >= 2 {
			p.Columns[column] = review
			added = append(added, Added{Column: column, Decision: review, Columns: ruled})
		}
	}
	for _, name := range fresh {
		t := s.Tables[name]
		var byRule []string
		for i, c := range t.Columns {
			if o := resolved[schema.ColumnRef{Table: t, Col: i}]; o.rule && o.decided && o.decision.Action != mask.Review {
				byRule = append(byRule, c.Name+"="+string(o.decision.Action))
			}
		}
		if len(byRule) > 0 || len(p.Tables[name]) == 0 {
			added = append(added, Added{Table: name, ByRule: byRule})
		}
	}
	slices.SortStableFunc(added, func(a, b Added) int { return cmp.Compare(a.Table, b.Table) })
	return added
}

// suggester proposes decisions. before holds what is decided already.
type suggester struct {
	groups     map[schema.ColumnRef][]schema.ColumnRef
	morphTypes map[schema.ColumnRef]bool
	before     mask.Decisions
}

func newSuggester(s *schema.Schema, before mask.Decisions) *suggester {
	g := &suggester{groups: s.Groups(), morphTypes: map[schema.ColumnRef]bool{}, before: before}
	for _, m := range s.Morphs {
		g.morphTypes[schema.ColumnRef{Table: m.Table, Col: m.TypeCol}] = true
	}
	return g
}

func (g *suggester) suggest(ref schema.ColumnRef) mask.Decision {
	switch {
	case g.morphTypes[ref]:
		return mask.Decision{Action: mask.Keep}
	case g.groups[ref] != nil:
		return suggestGroup(g.before, g.groups[ref])
	}
	return suggest(ref)
}

// suggestGroup gives related columns one common decision. If some of them are
// decided already, a new column follows them.
func suggestGroup(before mask.Decisions, group []schema.ColumnRef) mask.Decision {
	review := mask.Decision{Action: mask.Review}
	var found []mask.Decision
	for _, ref := range group {
		d, ok := before[ref]
		d = d.Plain()
		if ok && d.Action != mask.Review && !slices.Contains(found, d) {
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
		emails, ips := 0, 0
		rows := slices.ContainsFunc(group, namedID)
		for _, ref := range group {
			switch relatedTopic(ref, rows) {
			case "":
			case "unsure":
				return review
			case "email":
				emails++
				d.Action = mask.Hash
			case "ip":
				ips++
				d.Action = mask.Hash
			default:
				d.Action = mask.Hash
			}
		}
		if emails == len(group) {
			d.Action = mask.Email
		}
		if ip := (mask.Decision{Action: mask.IP}); ips == len(group) && Fits(group, ip) == nil {
			d = ip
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

// relatedTopic is the topic of a column in a group. rows says that a column of the
// group is just called id. Then an email_id is the number of a row.
func relatedTopic(ref schema.ColumnRef, rows bool) string {
	if rows && idOfPerson(ref.Column()) != "" {
		return ""
	}
	return keyTopicOf(ref)
}

// missedNumber recognises numbers such as contact and salary1. A new policy asks about
// them, but older versions kept them without a question.
func missedNumber(c schema.Column) bool {
	return Family(c) == "number" && (contactName(c) || len(nameWords(c.Name)) > len(schema.Words(c.Name)))
}

// personal reports whether a column looks personal by its name, and a new policy would
// hide it or ask about it for the first time. What only counts, or numbers the rows of a table of addresses, is left out.
func (g *suggester) personal(ref schema.ColumnRef) bool {
	topic := ownTopic(ref)
	if group := g.groups[ref]; group != nil {
		topic = relatedTopic(ref, slices.ContainsFunc(group, namedID))
	} else if topic == "unsure" && missedNumber(ref.Column()) {
		return true
	}
	if !slices.Contains(personalTopics, topic) || limitedSetting(ref) {
		return false
	}
	words := nameWords(ref.Column().Name)
	switch last := words[len(words)-1]; {
	case topic == "address" && slices.Contains(idWords, last), last == "count" && Family(ref.Column()) == "number":
		return false
	}
	return g.suggest(ref).Masks()
}

// suggest proposes a decision for a column without relations. It proposes keep
// only for structurally safe columns, and review whenever it is not sure.
func suggest(ref schema.ColumnRef) mask.Decision {
	t, c := ref.Table, ref.Column()
	if limitedSetting(ref) {
		return mask.Decision{Action: mask.Keep}
	}
	var tries []mask.Action
	topic := ownTopic(ref)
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
		for _, d := range birthMasks(c) {
			if mask.Compatible(t, ref.Col, d) == nil {
				return d
			}
		}
	case "secret", "text":
		tries = []mask.Action{mask.Redact, mask.Hash}
		if shortBinary(c) {
			tries = []mask.Action{mask.Hash, mask.Redact}
		}
	case "ip":
		tries = []mask.Action{mask.IP, mask.Hash}
	case "identifier":
		tries = []mask.Action{mask.Hash}
	case "uuid":
		tries = []mask.Action{mask.UUID, mask.Hash}
	}
	for _, a := range tries {
		d := mask.Decision{Action: a}
		if a == mask.Hash && !worthHashing(topic, c) {
			continue
		}
		if mask.Compatible(t, ref.Col, d) == nil {
			return d
		}
	}
	return mask.Decision{Action: mask.Review}
}

// birthMasks hides a date of birth. It is never only moved: with the dates of all other
// rows moved by the same distance, one known date would give it away.
func birthMasks(c schema.Column) []mask.Decision {
	words := nameWords(c.Name)
	last := words[len(words)-1]
	null := mask.Decision{Action: mask.Null}
	fixed := func(v string) []mask.Decision { return []mask.Decision{null, {Action: mask.Fixed, Value: v}} }
	switch {
	case c.DataType == "date":
		return fixed("2000-01-01")
	case c.DataType == "time":
		return fixed("00:00:00")
	case c.Kind == schema.KindTemporal:
		return fixed("2000-01-01 00:00:00")
	case (c.Kind == schema.KindInt || c.Kind == schema.KindString && c.Enum == nil) && (c.DataType == "year" || last == "year"):
		return fixed("2000")
	case c.Kind != schema.KindString || c.Enum != nil:
		return nil // Such as the month alone. A person decides.
	case slices.Contains([]string{"dob", "birth", "birthday", "birthdate", "date", "on", "born", "dateofbirth", "geburtsdatum", "geburtstag", "geboortedatum"}, last):
		return append(fixed("2000-01-01"), mask.Decision{Action: mask.Redact})
	}
	return []mask.Decision{null, {Action: mask.Redact}, {Action: mask.Hash}} // Such as the place of birth.
}

// shortBinary recognises fixed and short binary data, such as a UUID or a checksum. An
// app can stumble over an empty one, so it gets random looking bytes instead.
func shortBinary(c schema.Column) bool {
	const longest = 255
	return (c.DataType == "binary" || c.DataType == "varbinary") && c.Length <= longest
}

// worthHashing rejects columns so small that most values would look alike, and
// numbers that only mention a sensitive word, such as is_phone_verified.
func worthHashing(topic string, c schema.Column) bool {
	switch c.Kind {
	case schema.KindInt, schema.KindDecimal, schema.KindBit:
		return (topic == "phone" || topic == "ip" || topic == "identifier" || topic == "uuid") && slices.Contains([]string{"int", "bigint", "decimal"}, c.DataType)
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
	return c.Enum != nil || strings.EqualFold(c.DataType, "set") // The schema lists all values.
}

// topic words, checked in order. A phrase matches consecutive words of the
// column name, so "phone" matches work_phone but not phoneme.
var topics = []struct {
	topic   string
	phrases string
}{
	{"email", "email, e mail, mail"},
	{"ip", "ip, ips, ipv4, ipv6"},
	{"identifier", "mac address, mac, device id, imei, user agent"},
	{"secret", "password, passwd, pwd, passcode, secret, token, api key, private key, access key, otp, pin, cvv, cvc, " +
		"session, cookie, signature, salt, hash, recovery code, recovery codes, credential, credentials, auth"},
	{"phone", "phone, telephone, tel, landline, mobile, mob, cell, cellphone, msisdn, whatsapp, fax, contact no, contact number"},
	{"birth", "dob, birth, birthday, birthdate, born, dateofbirth, nacimiento, nascimento, naissance, nascita, geburtsdatum, geburtstag, geboortedatum"},
	{"identifier", "ssn, social security, passport, national id, aadhaar, aadhar, pan, tax id, tin, vat id, vat number, vat no, gstin, gst number, gst no, " +
		"iban, bic, swift, account no, account number, bank account, routing number, card, card number, license, licence, " +
		"uan, upi id, username, user name, login, handle, external id"},
	{"person", "first name, last name, middle name, mid name, full name, given name, family name, maiden name, surname, firstname, " +
		"lastname, fullname, fname, lname, f name, l name, nickname, contact name, customer name, client name, recipient, recipient name, billing name, " +
		"shipping name, cardholder, holder name, contact person, father name, mother name, spouse name, guardian name"},
	{"address", "address, addr, street, line1, line2, line 1, line 2, address1, address2"},
	{"text", "body, message, comment, comments, note, notes, remark, remarks, bio, biography, feedback, about"},
	// Known to be sensitive, but no mask is clearly right.
	{"unsure", "city, town, zip, zipcode, postcode, postal code, postal, pincode, lat, lng, lon, latitude, longitude, location, geo, " +
		"gender, sex, age, religion, caste, race, ethnicity, nationality, marital status, diagnosis, health, medical, blood, " +
		"disability, salary, wage, income, weight, height, political, orientation, number, num, no, code, ref, reference, identifier"},
}

// topicOf says why a column name looks sensitive, or returns "".
func topicOf(ref schema.ColumnRef) string {
	c := ref.Column()
	words := nameWords(c.Name)
	if c.Kind == schema.KindInt && len(words) > 2 && words[0] == "number" && words[1] == "of" {
		words = words[2:] // number_of_views is a count, the same as view_count.
	}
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
	// It holds nothing secret, but it is made to find one row, also from outside.
	if len(words) == 1 {
		switch words[0] {
		case "uuid", "guid":
			return "uuid"
		case "ulid":
			return "identifier" // A UUID is no ULID, so it would be as wrong as a hash.
		}
	}
	if len(words) == 1 && words[0] == "name" {
		table := schema.Words(ref.Table.Name)
		if len(table) > 0 && (schema.IsPerson(table[len(table)-1]) || hasContact(ref.Table)) {
			return "person"
		}
		return "unsure"
	}
	if contactName(c) {
		return "unsure"
	}
	return ""
}

// ownTopic is the topic of a column without relations. As a key it can be the number of
// a row, but a contact that refers to nothing is more likely a phone number.
func ownTopic(ref schema.ColumnRef) string {
	if !slices.Contains(ref.Table.Key, ref.Col) {
		return topicOf(ref)
	}
	if topic := keyTopicOf(ref); topic != "" || !contactName(ref.Column()) {
		return topic
	}
	return "unsure"
}

// hasContact reports whether a table holds an email address, a phone number or a
// date of birth. Then its "name" is most likely the name of a person. It can also
// be a company, but a mask that is not needed does no harm.
func hasContact(t *schema.Table) bool {
	return slices.ContainsFunc(t.Columns, func(c schema.Column) bool {
		words := nameWords(c.Name)
		// The name must end with the topic: email_subject is no address.
		is := func(topic string) bool {
			padded := " " + strings.Join(words, " ")
			for _, group := range topics {
				if group.topic == topic && slices.ContainsFunc(strings.Split(group.phrases, ", "),
					func(p string) bool {
						return strings.HasSuffix(padded, " "+p) || strings.HasSuffix(padded, " "+p+" number")
					}) {
					return true
				}
			}
			return false
		}
		text := c.Kind == schema.KindString && c.Enum == nil
		return text && is("email") || (text || c.DataType == "bigint") && is("phone") ||
			c.Kind == schema.KindTemporal && (is("birth") || strings.HasSuffix(" "+strings.Join(words, " "), " date of birth"))
	})
}

// keyTopicOf is topicOf for keys and for columns with relations. There, words
// such as "code" are normal, and address_id is the number of an address and not
// an address. National_id and the like are still sensitive, and so is an email_id
// that has room for an address.
func keyTopicOf(ref schema.ColumnRef) string {
	c := ref.Column()
	if topic := idOfPerson(c); topic != "" {
		return topic
	}
	words := nameWords(c.Name)
	padded := " " + strings.Join(words, " ") + " "
	isID := len(words) > 0 && slices.Contains(idWords, words[len(words)-1])
	for _, group := range topics {
		for _, phrase := range strings.Split(group.phrases, ", ") {
			if strings.Contains(padded, " "+phrase+" ") && !isReferenceWord(phrase) && (!isID || strings.HasSuffix(phrase, " id")) {
				return group.topic
			}
		}
	}
	// The text key of a session or token table is the secret itself.
	table := schema.Words(ref.Table.Name)
	isText := c.Kind == schema.KindString || c.Kind == schema.KindBinary
	if isText && len(table) > 0 && slices.Contains([]string{"session", "sessions", "token", "tokens"}, table[len(table)-1]) {
		return "secret"
	}
	return ""
}

func isReferenceWord(phrase string) bool {
	return slices.Contains([]string{"number", "num", "no", "code", "ref", "reference", "identifier"}, phrase)
}
