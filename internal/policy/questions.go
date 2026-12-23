package policy

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// Topic groups undecided columns that need the same kind of thought.
type Topic int

// Topics, in the order in which they are asked.
const (
	Times    Topic = iota // Times of records, such as created_at.
	Settings              // Types, states, codes and the like.
	Labels                // Names and titles, of things or of people.
	Files                 // Paths and addresses of files and pages.
	Content               // Free text and JSON.
	Personal              // The name of the column suggests personal data.
	Keys                  // Columns that relations tie together.
)

// Question is one decision to make: a column name in one or more tables.
type Question struct {
	Column string
	Refs   []schema.ColumnRef // The undecided columns, never empty.
	Rule   bool               // The answer goes to the rule for the name.
	Topic  Topic
	// Setting is set when all columns look like settings of the application, but
	// their type can hold any text. Only a person can decide to keep them.
	Setting bool
	// Personal is set when a column of the question looks personal, whatever the topic.
	Personal bool
}

// Clone returns an independent copy.
func (p *Policy) Clone() *Policy {
	out := &Policy{Tables: map[string]map[string]mask.Decision{}, Columns: maps.Clone(p.Columns)}
	for name, columns := range p.Tables {
		out.Tables[name] = maps.Clone(columns)
	}
	return out
}

// Questions lists what is undecided. With only, a question must concern at least
// one of these tables. Within a topic, names that are used most come first.
func (p *Policy) Questions(s *schema.Schema, only []string) []Question {
	groups := s.Groups()
	resolved := p.resolve(s)
	byKey := map[string]*Question{}
	var keys []string
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for i, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			o := resolved[ref]
			// A column that a rule must not cover waits for its own entry.
			waiting := o.refused != "" || o.decided && o.decision.Action == mask.Review
			if !waiting || c.Generated {
				continue
			}
			o.rule = o.rule && o.refused == ""
			// Equal names of another type are another question.
			key := strings.Join([]string{c.Name, Family(c), map[bool]string{true: "rule"}[o.rule]}, "\x00")
			q := Question{Column: c.Name, Rule: o.rule, Topic: TopicFor(ref)}
			if g := groups[ref]; g != nil {
				key = "group\x00" + g[0].String()
				q.Topic = Keys
			}
			if byKey[key] == nil {
				byKey[key] = &q
				keys = append(keys, key)
			}
			byKey[key].Refs = append(byKey[key].Refs, ref)
			byKey[key].Personal = byKey[key].Personal || TopicFor(ref) == Personal
			// One table can make a harmless name personal.
			byKey[key].Topic = max(byKey[key].Topic, q.Topic)
		}
	}
	var out []Question
	for _, key := range keys {
		q := *byKey[key]
		q.Setting = !slices.ContainsFunc(q.Refs, func(r schema.ColumnRef) bool { return groups[r] != nil || !TextSetting(r) })
		if only == nil || slices.ContainsFunc(q.Refs, func(r schema.ColumnRef) bool { return slices.Contains(only, r.Table.Name) }) {
			out = append(out, q)
		}
	}
	slices.SortStableFunc(out, func(a, b Question) int {
		return cmp.Or(cmp.Compare(a.Topic, b.Topic), cmp.Compare(len(b.Refs), len(a.Refs)), cmp.Compare(a.Column, b.Column))
	})
	return out
}

var (
	settingWords = strings.Fields("type types status state key locale language timezone currency mime extension driver queue connection " +
		"version format color colour icon code codes method event action provider protocol unit iso symbol guard scope scopes order " +
		"sort tab kind level mode category role permission model class handler structure frequency scale carrier transport transports " +
		"changelog editor source nature batch migration theme layout position priority sequence")
	labelWords   = strings.Fields("name names title titles label labels caption heading slug slugs")
	fileWords    = strings.Fields("url urls uri link links path paths file files filename image images photo photos avatar logo icon website endpoint redirect")
	settingKinds = map[string]bool{"char": true, "varchar": true, "tinytext": true, "enum": true, "set": true}
)

// TopicFor sorts a column by its name and type. It only decides how a question
// is asked, never what the answer is.
func TopicFor(ref schema.ColumnRef) Topic {
	c := ref.Column()
	words := schema.Words(c.Name)
	last := ""
	if len(words) > 0 {
		last = words[len(words)-1]
	}
	if c.Kind == schema.KindTemporal {
		if topicOf(ref) == "birth" || topicOf(ref) == "unsure" {
			return Personal
		}
		return Times
	}
	short := settingKinds[strings.ToLower(c.DataType)]
	if short && (slices.Contains(settingWords, last) || isReferenceWord(last)) && (topicOf(ref) == "" || topicOf(ref) == "unsure") {
		return Settings
	}
	if slices.Contains(labelWords, last) && c.Kind == schema.KindString {
		return Labels
	}
	if topicOf(ref) != "" {
		return Personal
	}
	if slices.ContainsFunc(words, func(w string) bool { return slices.Contains(fileWords, w) }) && c.Kind == schema.KindString {
		return Files
	}
	return Content
}

// MaskFor picks a mask that fits all of the columns, or returns false.
func MaskFor(s *schema.Schema, refs []schema.ColumnRef) (mask.Decision, bool) {
	c := refs[0].Column()
	act := func(actions ...mask.Action) (out []mask.Decision) {
		for _, a := range actions {
			d := mask.Decision{Action: a}
			if a == mask.DateShift {
				d.MaxDays = mask.DefaultShiftDays
			}
			out = append(out, d)
		}
		return out
	}
	fixed := func(v string) mask.Decision { return mask.Decision{Action: mask.Fixed, Value: v} }
	var tries []mask.Decision
	switch {
	case s.Groups()[refs[0]] != nil:
		tries = act(mask.Hash)
	case c.Enum != nil:
		tries = act(mask.Null)
		if len(c.Enum) > 0 {
			tries = append(tries, fixed(c.Enum[0]))
		}
	case strings.EqualFold(c.DataType, "set"):
		tries = act(mask.Null)
	case topicOf(refs[0]) == "birth" && len(birthMasks(c)) > 0:
		tries = birthMasks(c)
	case c.Kind == schema.KindString && (TopicFor(refs[0]) == Settings || topicOf(refs[0]) == "identifier" || topicOf(refs[0]) == "ip"),
		shortBinary(c):
		tries = act(mask.Hash, mask.Redact)
	case c.Kind == schema.KindString, c.Kind == schema.KindBinary, c.Kind == schema.KindJSON:
		tries = act(mask.Redact, mask.Hash, mask.Null)
	case c.Kind == schema.KindTemporal:
		tries = append(act(mask.DateShift, mask.Null), fixed("00:00:00"))
	default:
		tries = append(act(mask.Null), fixed("0"))
		tries = append(tries, act(mask.Hash)...)
	}
	if v, ok := workingValue(c); ok && s.Groups()[refs[0]] == nil {
		tries = append([]mask.Decision{fixed(v)}, tries...)
	}
	// What init itself would suggest is better, if it is a mask.
	if d := suggest(refs[0]); d.Masks() && s.Groups()[refs[0]] == nil {
		tries = append([]mask.Decision{d}, tries...)
	}
	for _, d := range tries {
		if Fits(refs, d) == nil {
			return d, true
		}
	}
	return mask.Decision{}, false
}

// Fits says why a decision cannot be used on all of the columns.
func Fits(refs []schema.ColumnRef, d mask.Decision) error {
	for _, ref := range refs {
		if err := mask.Compatible(ref.Table, ref.Col, d); err != nil {
			return err
		}
	}
	return nil
}

// Answer stores one decision for all columns of a question.
func (p *Policy) Answer(q Question, d mask.Decision) {
	if q.Rule {
		p.Columns[q.Column] = d
		return
	}
	p.Set(q.Refs, d)
}

// AnswerMask masks the columns of a question. If no mask fits all of them, each
// gets its own. It returns the columns that no mask fits, which stay undecided.
func (p *Policy) AnswerMask(s *schema.Schema, q Question) []schema.ColumnRef {
	short := func(r schema.ColumnRef) bool { return shortBinary(r.Column()) }
	// A BLOB is emptied and a short binary value is not, so they get no common mask.
	mixed := slices.ContainsFunc(q.Refs, short) && slices.ContainsFunc(q.Refs, func(r schema.ColumnRef) bool { return !short(r) })
	if d, ok := MaskFor(s, q.Refs); ok && (!mixed || s.Groups()[q.Refs[0]] != nil) {
		p.Answer(q, d)
		return nil
	}
	var left []schema.ColumnRef
	for _, ref := range q.Refs {
		if d, ok := MaskFor(s, []schema.ColumnRef{ref}); ok {
			p.Set([]schema.ColumnRef{ref}, d)
		} else {
			left = append(left, ref)
		}
	}
	if len(left) == 0 && q.Rule {
		delete(p.Columns, q.Column) // Every column has an entry now.
	}
	return left
}

// Set gives columns their own entries.
func (p *Policy) Set(refs []schema.ColumnRef, d mask.Decision) {
	for _, ref := range refs {
		p.set(ref.Table.Name, ref.Column().Name, d)
	}
}

// Unset removes the own entries of columns, so that a rule decides again.
func (p *Policy) Unset(refs []schema.ColumnRef) {
	for _, ref := range refs {
		delete(p.Tables[ref.Table.Name], ref.Column().Name)
	}
}
