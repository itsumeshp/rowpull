package policy

import (
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

var (
	// flagWords end the name of a yes or no.
	flagWords = strings.Fields("required enabled disabled active inactive visible hidden optional mandatory published verified confirmed " +
		"set sent allowed featured approved completed")
	// orderWords come before "no" or "number" in a position, such as index_no.
	orderWords = strings.Fields("index sort display line row page position slot step level column")
	// textSettings end the names of settings that apps store as text. Words for a
	// code, a key, an event or a source are left out: those hold coupons, tokens and
	// titles as well.
	textSettings = strings.Fields("type types status kind level mode category color colour theme layout position order sort priority " +
		"unit format mime locale language timezone currency guard method frequency visibility permission role carrier direction alignment")
	// ownNames are things whose names the application gives, not a person.
	ownNames = strings.Fields("option setting config field menu module feature permission role status type template theme plan unit currency language")
)

// limitedSetting recognises settings that cannot hold personal data: a yes or no about
// something, the number of a position, the code of a currency, and the names in a table
// such as countries. Both name and type must fit.
func limitedSetting(ref schema.ColumnRef) bool {
	c := ref.Column()
	words := nameWords(c.Name)
	if len(words) == 0 || slices.Contains(ref.Table.Key, ref.Col) {
		return false
	}
	last := words[len(words)-1]
	if name := strings.Join(words, " "); shortText(c) && c.Length <= 3 && (name == "currency" || name == "currency code") {
		return true
	}
	if (last == "code" || last == "iso" || c.Name == "name") && (shortText(c) || c.Kind == schema.KindInt) && referenceTable(ref.Table) {
		return true
	}
	if c.Boolean && flagName(words) {
		// Whether a phone is verified tells no phone. Whether somebody has a passport
		// or a disability is personal in itself.
		return !mentions(words, "unsure", "birth", "ip", "identifier")
	}
	if c.Kind != schema.KindInt || len(words) < 2 || !slices.Contains([]string{"no", "num", "number"}, last) {
		return false
	}
	return !slices.ContainsFunc(words[:len(words)-1], func(w string) bool { return !slices.Contains(orderWords, w) })
}

func shortText(c schema.Column) bool {
	const longest = 255
	return c.Kind == schema.KindString && slices.Contains([]string{"char", "varchar", "tinytext"}, strings.ToLower(c.DataType)) && c.Length <= longest
}

// referenceTables hold the same rows in every application.
var referenceTables = strings.Fields("country countries currency currencies language languages timezone timezones locale locales")

// referenceTable recognises such a table by its exact name. One that says something
// about people, such as the languages that a user speaks, is left out.
func referenceTable(t *schema.Table) bool {
	return slices.Contains(referenceTables, strings.ToLower(t.Name)) && !slices.ContainsFunc(t.Columns, func(c schema.Column) bool {
		words := nameWords(c.Name)
		if len(words) > 0 && words[len(words)-1] == "code" {
			return slices.ContainsFunc(words, schema.IsPerson) // A phone_code is the one of the country.
		}
		return slices.ContainsFunc(words, schema.IsPerson) || mentions(words, "email", "phone", "birth", "ip", "identifier", "address") ||
			mentions(words, "person") && strings.Join(words, " ") != "full name" // The long name of a country.
	})
}

func flagName(words []string) bool {
	first, last := words[0], words[len(words)-1]
	if slices.Contains(flagWords, last) {
		return true
	}
	return len(words) > 1 && slices.Contains([]string{"is", "has", "can"}, first) && !slices.Contains([]string{"for", "by", "with", "from", "to", "name"}, last)
}

// mentions reports whether a name contains a phrase of one of the topics. Words
// such as "number" say nothing alone.
func mentions(words []string, of ...string) bool {
	padded := " " + strings.Join(words, " ") + " "
	for _, group := range topics {
		if slices.Contains(of, group.topic) && slices.ContainsFunc(strings.Split(group.phrases, ", "), func(p string) bool {
			return !isReferenceWord(p) && strings.Contains(padded, " "+p+" ")
		}) {
			return true
		}
	}
	return false
}

// TextSetting recognises short text that looks like a setting of the application.
// The name is only a hint, because text can hold anything. So these columns are
// hidden until a person decides to keep them.
func TextSetting(ref schema.ColumnRef) bool {
	c := ref.Column()
	if c.Enum != nil || !shortText(c) ||
		slices.Contains(ref.Table.Key, ref.Col) || topicOf(ref) != "" {
		return false
	}
	words := nameWords(c.Name)
	if len(words) == 0 {
		return false
	}
	if personalTable(ref.Table) {
		return false
	}
	last := words[len(words)-1]
	switch {
	case slices.Contains(textSettings, last), flagName(words):
		return true
	case last == "state": // Of a person, or next to an address, it is a part of the address.
		return !peopleTable(ref.Table) && !slices.ContainsFunc(ref.Table.Columns, func(c schema.Column) bool {
			w := nameWords(c.Name)
			return mentions(w, "address", "unsure") || slices.Contains(w, "country")
		})
	case last == "name" || last == "label":
		return len(words) == 2 && slices.Contains(ownNames, words[0])
	}
	return false
}

// workingValue is a constant that hides a text and still works in most apps, where
// "[redacted]" would be a broken link or an unknown time zone.
func workingValue(c schema.Column) (string, bool) {
	words := nameWords(c.Name)
	if len(words) == 0 || c.Kind != schema.KindString || c.Enum != nil {
		return "", false
	}
	switch last := words[len(words)-1]; {
	case last == "url" || last == "uri" || last == "website":
		return "https://example.test/", true // .test is reserved and never answers.
	case last == "color" || last == "colour":
		return "#000000", true
	case last == "timezone":
		return "UTC", true
	case last == "locale" || last == "language":
		return "en", true
	case last == "currency":
		return "USD", true
	case flagName(words):
		return "0", true
	}
	return "", false
}

// LooksPersonal reports whether showing a column deserves a second question.
func LooksPersonal(ref schema.ColumnRef) bool {
	if limitedSetting(ref) {
		return false // An index_no and is_mobile_verified only sound like it.
	}
	d := suggest(ref)
	// A blood_type is personal, although it ends like the name of a setting.
	return TopicFor(ref) == Personal || d.Masks() || mentions(nameWords(ref.Column().Name), "unsure")
}

// Care says how much thought it takes to show the real values of columns.
type Care int

// Care, from least to most.
const (
	AppData        Care = iota // Name and type look like settings of the application.
	CheckFirst                 // Not personal by name, but it could hold anything.
	LikelyPersonal             // At least one column looks personal.
)

// CareFor sorts columns that are shown or hidden together. joined says that
// relations tie them to other columns.
func CareFor(refs []schema.ColumnRef, joined bool) Care {
	care := AppData
	for _, ref := range refs {
		// The title of a diagnosis is personal, although "title" says nothing.
		if LooksPersonal(ref) || joined && keyTopicOf(ref) != "" || personalTable(ref.Table) && !limitedSetting(ref) || aboutPerson(ref) {
			return LikelyPersonal
		}
		if joined || !TextSetting(ref) && !plainValue(ref) && !limitedSetting(ref) {
			care = CheckFirst
		}
	}
	return care
}

// aboutPerson recognises text in a table of people, such as the designation of a user.
// Only what looks like a setting is left out.
func aboutPerson(ref schema.ColumnRef) bool {
	c := ref.Column()
	return c.Kind == schema.KindString && c.Enum == nil && !TextSetting(ref) && peopleTable(ref.Table)
}

// peopleTable reports whether each row of a table is most likely a person.
func peopleTable(t *schema.Table) bool {
	words := schema.Words(t.Name)
	if len(words) > 0 && schema.IsPerson(words[len(words)-1]) {
		return true
	}
	// Such as user_personal_data. The name alone is not enough: user_menus is no person.
	return hasContact(t) && slices.ContainsFunc(words, func(w string) bool {
		return schema.IsPerson(w) || w == "personal" || w == "profile" || w == "profiles"
	})
}

// plainValue recognises columns whose type leaves no room for text: numbers, yes or
// no, and fixed lists. A key is left out, and so is a table about something personal.
func plainValue(ref schema.ColumnRef) bool {
	c := ref.Column()
	if slices.Contains(ref.Table.Key, ref.Col) || personalTable(ref.Table) {
		return false
	}
	switch c.Kind {
	case schema.KindInt, schema.KindDecimal, schema.KindFloat, schema.KindBit:
		return true
	}
	return c.Enum != nil || strings.EqualFold(c.DataType, "set")
}

// personalTable reports whether a table is about something personal in itself. The
// type of a gender or of a disability tells it.
func personalTable(t *schema.Table) bool {
	words := schema.Words(t.Name)
	for i, w := range words {
		words[i] = schema.Singular(w)
	}
	return mentions(words, "unsure", "birth", "ip", "identifier", "secret")
}

// Listable reports whether the keys of a table may be shown to somebody who is
// looking for a record: one plain number, tied to nothing that looks personal.
func Listable(s *schema.Schema, t *schema.Table) bool {
	if len(t.Key) != 1 || t.Columns[t.Key[0]].Kind != schema.KindInt || t.Columns[t.Key[0]].DataType == "year" {
		return false
	}
	ref := schema.ColumnRef{Table: t, Col: t.Key[0]}
	group := s.Groups()[ref]
	if group == nil {
		return ownTopic(ref) == ""
	}
	return !slices.ContainsFunc(group, func(r schema.ColumnRef) bool { return keyTopicOf(r) != "" })
}

var (
	identifiers = []struct{ kind, phrases string }{
		{"email", "email, email address, email id"},
		{"phone", "phone, phone number, phone no, mobile, mobile number, mobile no, mobile phone, telephone, cellphone, msisdn, " +
			"whatsapp, whatsapp number, contact number, contact no"},
		{"username", "username, user name, login, login id"},
		{"national id", "aadhaar, aadhaar number, aadhaar no, pan number, pan no, passport number, passport no, ssn"},
	}
	holders = strings.Fields("user customer member contact client employee student patient guest primary registered")
)

// Identifier says which personal identifier a column holds, such as "phone", or
// returns "". The whole name must fit: support_email is a setting of the shop.
func Identifier(ref schema.ColumnRef) string {
	c := ref.Column()
	if c.Generated || c.Enum != nil || c.Kind != schema.KindString && c.DataType != "bigint" {
		return ""
	}
	words := nameWords(c.Name)
	if len(words) > 1 && slices.Contains(holders, words[0]) && !(words[0] == "contact" || words[0] == "user" && words[1] == "name") {
		words = words[1:]
	}
	name := strings.Join(words, " ")
	for _, id := range identifiers {
		if slices.Contains(strings.Split(id.phrases, ", "), name) {
			return id.kind
		}
	}
	return ""
}

// Change is what a person switched while reviewing earlier decisions. Each column gets
// the mask that suits it. Only related columns need a common one.
func (p *Policy) Change(s *schema.Schema, refs []schema.ColumnRef, visible bool) (left []schema.ColumnRef) {
	if visible {
		p.Show(s, refs)
		return nil
	}
	if len(refs) > 0 && s.Groups()[refs[0]] != nil {
		return p.AnswerMask(s, Question{Column: refs[0].Column().Name, Refs: refs})
	}
	for _, ref := range refs {
		left = append(left, p.AnswerMask(s, Question{Column: ref.Column().Name, Refs: []schema.ColumnRef{ref}})...)
	}
	return left
}

// Show keeps the real values of columns that a person has chosen by name. Those that
// look personal get a mark, so that nobody is warned or asked about them again.
func (p *Policy) Show(s *schema.Schema, refs []schema.ColumnRef) {
	sug := newSuggester(s, nil)
	for _, ref := range refs {
		d, _ := p.Decision(ref.Table.Name, ref.Column().Name)
		// A mask never allows leftovers, so there is only something to keep for keep.
		p.Set([]schema.ColumnRef{ref}, mask.Decision{Action: mask.Keep, AllowLeftovers: d.AllowLeftovers, Personal: d.Personal || sug.personal(ref)})
	}
}

// MovedBirths lists dates of birth that are only moved. That was the default once. All
// dates move together now, so it hides less than it seems to.
func (p *Policy) MovedBirths(s *schema.Schema) []schema.ColumnRef {
	return p.columns(s, func(ref schema.ColumnRef, d mask.Decision) bool {
		return d.Action == mask.DateShift && topicOf(ref) == "birth"
	})
}

// ShownPersonal lists columns that look personal and are kept, although a new policy
// would hide them and nobody has marked them. Older versions missed some names.
func (p *Policy) ShownPersonal(s *schema.Schema) []schema.ColumnRef {
	sug := newSuggester(s, nil)
	return p.columns(s, func(ref schema.ColumnRef, d mask.Decision) bool {
		return d.Action == mask.Keep && !d.Personal && sug.personal(ref)
	})
}

// columns lists the decided columns that match, in a fixed order.
func (p *Policy) columns(s *schema.Schema, match func(schema.ColumnRef, mask.Decision) bool) []schema.ColumnRef {
	resolved := p.resolve(s)
	var out []schema.ColumnRef
	for _, name := range s.TableNames() {
		for i := range s.Tables[name].Columns {
			ref := schema.ColumnRef{Table: s.Tables[name], Col: i}
			if o := resolved[ref]; o.decided && match(ref, o.decision) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// Hide gives these columns the mask that a new policy would have. A rule changes as a
// whole, and related columns change together. What no mask fits stays as it is.
func (p *Policy) Hide(s *schema.Schema, refs []schema.ColumnRef) {
	byRule := map[string][]schema.ColumnRef{}
	resolved := p.resolve(s)
	groups, sug := s.Groups(), newSuggester(s, nil)
	for _, ref := range refs {
		name := ref.Column().Name
		if group := groups[ref]; group != nil {
			if d := sug.suggest(ref); d.Masks() {
				// A table that the policy does not list must stay new, so that somebody sees it.
				p.Set(slices.DeleteFunc(slices.Clone(group), func(r schema.ColumnRef) bool { return p.Tables[r.Table.Name] == nil }), d)
			}
			continue
		}
		if resolved[ref].rule {
			byRule[name] = append(byRule[name], ref)
			continue
		}
		p.AnswerMask(s, Question{Column: name, Refs: []schema.ColumnRef{ref}})
	}
	for _, name := range sortedKeys(byRule) {
		p.AnswerMask(s, Question{Column: name, Refs: byRule[name], Rule: true})
	}
}

// Changed lists the columns whose decision differs between two policies.
func (p *Policy) Changed(s *schema.Schema, other *Policy) []schema.ColumnRef {
	now := other.Decisions(s)
	return p.columns(s, func(ref schema.ColumnRef, d mask.Decision) bool { return now[ref] != d })
}
