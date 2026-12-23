package relations

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Status says how sure a guess is.
type Status int

// Statuses, from the best guess to none.
const (
	Clear     Status = iota // The name says exactly one table.
	Likely                  // One table fits, but the name says it less directly.
	Doubtful                // One table fits by name, but the data does not.
	Ambiguous               // Several tables fit.
	Unknown                 // A type and id pair whose tables cannot be found.
	NoTarget                // Named like a relation, but no table fits. Often an external id.
)

func (s Status) String() string {
	return [...]string{"clear", "likely", "doubtful", "ambiguous", "unknown", "no target"}[s]
}

// Target is a possible parent.
type Target struct {
	Table *schema.Table
	Cols  []int
}

// Finding is a column, or an id and type pair, that looks like a relation that
// neither the database nor the relations file declares. It is a guess, and
// nothing in rowpull ever follows it.
type Finding struct {
	Child   *schema.Table
	Cols    []int // The id column, then the type column of a pair.
	Pair    bool
	Status  Status
	Targets []Target
	// Types maps type values to tables. If it is set, the pair is polymorphic
	// and Targets lists the same tables.
	Types map[string]*schema.Table
	// Unmapped lists type values without a table that are safe to print.
	Unmapped []string
	Note     string
	// Quiet is set when there is no table because there cannot be one, such as for
	// the id of another system.
	Quiet bool
	// Found and Checked count the sampled values, see Weigh.
	Found, Checked int
}

// Proven reports whether every sampled value exists in the target. It can only
// refute a guess that the name makes already: small numbers exist in most tables.
func (f Finding) Proven() bool { return f.Checked > 0 && f.Found == f.Checked }

// Undeclared reports whether the finding names a table that could be followed.
func (f Finding) Undeclared() bool { return f.Status != NoTarget }

// Lost reports whether the column looks like a link, but no table is known for it.
func (f Finding) Lost() bool { return f.Status == NoTarget && !f.Quiet }

// String describes the finding without any row value except type names.
func (f Finding) String() string {
	var b strings.Builder
	b.WriteString(f.Child.Name + "(" + strings.Join(f.Child.ColumnNames(f.Cols), ", ") + ")")
	for i, t := range f.Targets {
		if i == 0 {
			b.WriteString(" -> ")
		} else {
			b.WriteString(" or ")
		}
		b.WriteString(t.Table.Name + "(" + strings.Join(t.Table.ColumnNames(t.Cols), ", ") + ")")
	}
	if len(f.Targets) == 0 {
		b.WriteString(" -> ?")
	}
	return b.String()
}

// Values returns the distinct values of a type column, or nil if they are not
// known. Detect works without them, but finds less.
type Values func(t *schema.Table, col int) []string

type detector struct {
	s      *schema.Schema
	values Values
	byName map[string][]*schema.Table
	// typed lists tables with the key (id, type), where one table holds several
	// kinds of things.
	typed []Target
}

// Detect finds undeclared relations by name. The order is fixed.
func Detect(s *schema.Schema, c Config, values Values) []Finding {
	if values == nil {
		values = func(*schema.Table, int) []string { return nil }
	}
	d := &detector{s: s, values: values, byName: map[string][]*schema.Table{}}
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		key := schema.NameKey(schema.Words(name))
		d.byName[key] = append(d.byName[key], t)
		if target, ok := typedKey(t); ok {
			d.typed = append(d.typed, target)
		}
	}
	done := usedColumns(s)
	for _, ig := range c.Ignore {
		if t, cols, err := columns(s, ig.Table, ig.Columns); err == nil {
			for _, col := range cols {
				done[schema.ColumnRef{Table: t, Col: col}] = true
			}
		}
	}
	var out []Finding
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for col, c := range t.Columns {
			if c.Generated || done[schema.ColumnRef{Table: t, Col: col}] {
				continue
			}
			f, ok := d.column(t, col, done)
			if ok {
				slices.SortFunc(f.Targets, func(a, b Target) int { return cmp.Compare(a.Table.Name, b.Table.Name) })
				out = append(out, f)
			}
		}
	}
	return out
}

// typedKey recognises a key made of (id, type).
func typedKey(t *schema.Table) (Target, bool) {
	if len(t.Key) != 2 {
		return Target{}, false
	}
	id, typ := t.Key[0], t.Key[1]
	if strings.EqualFold(t.Columns[id].Name, "type") {
		id, typ = typ, id
	}
	isID := slices.Contains([]string{"id", "uuid"}, strings.ToLower(t.Columns[id].Name))
	if !isID || !strings.EqualFold(t.Columns[typ].Name, "type") || t.Columns[typ].Kind != schema.KindString {
		return Target{}, false
	}
	return Target{t, []int{id, typ}}, true
}

var (
	// userRoles are names for a user in another role.
	userRoles = strings.Fields("owner author creator editor assignee reviewer approver actor causer moderator uploader")
	// otherPeople are words for a person besides schema.IsPerson. They are only used for ids.
	otherPeople = strings.Fields("buyer seller payer payee sender receiver requester")
	// providers start the names of ids that another system gave out.
	providers = strings.Fields("external stripe paypal razorpay paddle braintree google facebook twitter github gitlab linkedin apple " +
		"microsoft slack remote provider third foreign vendor")
	// noLinks come before "id" in numbers of a person or a login, not of a row.
	noLinks = strings.Fields("national tax vat government mac email login")
	idWords = []string{"id", "uuid", "guid", "ulid"}
	// actions are what a person does to a row. Only after one of them does "by" name
	// a person: order_by, sort_by and group_by are settings. The data cannot tell
	// the two apart, because almost any small number is also the id of a user.
	actions = strings.Fields("created updated modified edited changed deleted removed trashed archived restored approved rejected accepted " +
		"declined denied reviewed verified validated confirmed checked assigned owned authored written posted published submitted " +
		"requested uploaded added inserted entered recorded registered invited referred reported resolved closed opened reopened " +
		"cancelled canceled completed finished started ended paid received sent issued signed processed handled managed moderated " +
		"blocked banned suspended locked unlocked granted revoked marked read seen viewed scheduled booked reserved ordered " +
		"purchased bought sold organized organised hosted taught led prepared generated imported exported triggered initiated " +
		"performed done made given taken collected delivered picked packed shipped refunded activated deactivated enabled disabled " +
		"pinned liked followed voted commented answered replied tested inspected audited authorized authorised maintained")
)

func (d *detector) column(t *schema.Table, col int, done map[schema.ColumnRef]bool) (Finding, bool) {
	words := schema.Words(t.Columns[col].Name)
	if len(words) < 2 {
		return Finding{}, false
	}
	f := Finding{Child: t, Cols: []int{col}, Status: NoTarget}
	last := words[len(words)-1]
	if last == "by" && slices.Contains(actions, words[len(words)-2]) || last == "to" && words[len(words)-2] == "assigned" {
		f = d.users(f)
		f.Quiet = f.Status == NoTarget && t.Columns[col].Kind == schema.KindString // Most likely a name.
		return f, true
	}
	subject := words[:len(words)-1]
	// It names its own table, such as wp_posts.post_id.
	ownName := strings.HasSuffix(schema.NameKey(schema.Words(t.Name)), schema.NameKey(subject))
	external := slices.ContainsFunc(subject, func(w string) bool { return slices.Contains(providers, w) })
	if last == "ref" {
		if external {
			f.Note, f.Quiet = "named like the id of another system", true
			return f, true
		}
		return d.reference(f, subject), !ownName
	}
	if !slices.Contains(idWords, last) {
		return Finding{}, false
	}
	if ownKey(t, col) && schema.NameKey(subject) == schema.NameKey(schema.Words(t.Name)) {
		return Finding{}, false // The key of the table itself, such as posts.post_id.
	}
	if slices.Contains(providers, subject[0]) {
		f.Note, f.Quiet = "named like the id of another system", true
		return f, true
	}
	if typ, ok := typeColumn(t, subject); ok && !done[schema.ColumnRef{Table: t, Col: typ}] {
		if pair, ok := d.pair(t, col, typ, subject); ok {
			return pair, true
		}
	}
	if last == "id" && len(subject) > 1 && subject[len(subject)-1] == "by" && slices.Contains(actions, subject[len(subject)-2]) {
		return d.users(f), true // created_by_id
	}

	for drop := range subject {
		found, exact := d.tables(t, subject[drop:])
		var mismatch string
		for _, parent := range found {
			target, ok := keyFor(parent, last)
			switch {
			case !ok:
			case t.Columns[col].Kind != parent.Columns[target.Cols[0]].Kind:
				mismatch = "the type differs from " + parent.Name + "." + parent.Columns[target.Cols[0]].Name
			default:
				f.Targets = append(f.Targets, target)
			}
		}
		if len(f.Targets) == 0 && len(found) == 0 {
			f.Targets = d.typedByValue(t.Columns[col], subject[drop:])
			exact = true
		}
		if len(f.Targets) > 0 {
			f.Status = Likely
			if len(f.Targets) > 1 {
				f.Status = Ambiguous
			} else if exact && drop == 0 {
				f.Status = Clear
			} else {
				f.doubtNarrow()
			}
			return f, true
		}
		if mismatch != "" {
			f.Note, f.Quiet = mismatch, ownName // A tokens.token_id is no link to another row.
			return f, true
		}
	}
	person := subject[len(subject)-1]
	switch {
	case ownKey(t, col) && ownName:
		return Finding{}, false
	case len(subject) == 1 && subject[0] == "parent":
		if target, ok := keyFor(t, last); ok && t.Columns[target.Cols[0]].Kind == t.Columns[col].Kind {
			f.Status, f.Targets = Likely, []Target{target}
		}
	case slices.Contains(userRoles, person):
		return d.users(f), true
	case schema.IsPerson(person) || slices.Contains(otherPeople, person):
		// Many apps keep all kinds of people in one table.
		if f = d.users(f); f.Status == Clear {
			f.Status, f.Note = Likely, "no table is named after "+person
			f.doubtNarrow()
		}
		return f, true
	}
	switch {
	case external:
		f.Note, f.Quiet = "named like the id of another system", true
	case ownName || slices.Contains(noLinks, person):
		f.Note, f.Quiet = "names no other table", true
	}
	return f, true
}

// reference handles names such as order_ref. It can be a link or a number that people
// see, so it is never clear.
func (d *detector) reference(f Finding, subject []string) Finding {
	f.Note = "it can be a link or a number that people see"
	found, exact := d.tables(f.Child, subject)
	if !exact {
		return f
	}
	for _, t := range found {
		if target, ok := keyFor(t, "id"); ok && t.Columns[target.Cols[0]].Kind == f.Child.Columns[f.Cols[0]].Kind {
			f.Targets = append(f.Targets, target)
		}
	}
	switch len(f.Targets) {
	case 0:
	case 1:
		f.Status = Likely
		f.doubtNarrow()
	default:
		f.Status = Ambiguous
	}
	return f
}

func ownKey(t *schema.Table, col int) bool { return len(t.Key) == 1 && t.Key[0] == col }

// doubtNarrow lowers a likely guess for a small number type. Values up to 127 exist
// in every larger table, so they prove nothing.
func (f *Finding) doubtNarrow() {
	c := f.Child.Columns[f.Cols[0]]
	if narrow(c) && !narrow(f.Targets[0].Table.Columns[f.Targets[0].Cols[0]]) {
		f.Status, f.Note = Doubtful, "only a part of the name fits, and "+c.DataType+" is too small for that id"
	}
}

// narrow reports whether a column holds only small numbers.
func narrow(c schema.Column) bool { return c.DataType == "tinyint" || c.DataType == "smallint" }

// users points a column such as created_by to the table of users.
func (d *detector) users(f Finding) Finding {
	found, _ := d.tables(f.Child, []string{"user"})
	for _, t := range found {
		if target, ok := keyFor(t, "id"); ok && t.Columns[target.Cols[0]].Kind == f.Child.Columns[f.Cols[0]].Kind {
			f.Targets = append(f.Targets, target)
		}
	}
	switch len(f.Targets) {
	case 0:
		f.Note = "no table of users fits"
	case 1:
		f.Status = Clear
	default:
		f.Status = Ambiguous
	}
	return f
}

// tables finds the tables for a subject. Besides contacts for "contact" it tries
// the prefixes of the child: in oauth_access_tokens, "client" can also mean
// oauth_clients. exact is false if only such a table was found.
func (d *detector) tables(child *schema.Table, subject []string) (found []*schema.Table, exact bool) {
	key := schema.NameKey(subject)
	found = slices.Clone(d.byName[key])
	exact = len(found) > 0
	words := schema.Words(child.Name)
	for n := len(words); n > 0; n-- {
		more := slices.DeleteFunc(slices.Clone(d.byName[schema.NameKey(words[:n])+key]), func(t *schema.Table) bool { return t == child })
		if len(more) > 0 {
			return append(found, more...), exact
		}
	}
	return found, exact
}

// keyFor returns the column that an id with this last word refers to.
func keyFor(t *schema.Table, last string) (Target, bool) {
	if last != "id" {
		for _, idx := range t.Uniques {
			if len(idx.Parts) == 1 && idx.Parts[0].Expr == "" && strings.EqualFold(t.Columns[idx.Parts[0].Col].Name, last) {
				return Target{t, []int{idx.Parts[0].Col}}, true
			}
		}
	}
	if len(t.Key) == 1 {
		return Target{t, t.Key}, true
	}
	if typed, ok := typedKey(t); ok {
		return Target{t, typed.Cols[:1]}, true
	}
	return Target{}, false
}

// typedByValue finds tables with the key (id, type) that hold the subject as a
// type: page_id refers to entities(id) if "page" is one of the entity types.
func (d *detector) typedByValue(c schema.Column, subject []string) []Target {
	var out []Target
	for _, t := range d.typed {
		if t.Table.Columns[t.Cols[0]].Kind != c.Kind {
			continue
		}
		if slices.ContainsFunc(d.values(t.Table, t.Cols[1]), func(v string) bool { return className(v) == schema.NameKey(subject) }) {
			out = append(out, Target{t.Table, t.Cols[:1]})
		}
	}
	return out
}

func typeColumn(t *schema.Table, subject []string) (int, bool) {
	want := append(slices.Clone(subject), "type")
	for i, c := range t.Columns {
		if c.Kind == schema.KindString && !c.Generated && slices.Equal(schema.Words(c.Name), want) {
			return i, true
		}
	}
	return 0, false
}

// className returns the comparable form of the last part of a class name.
func className(value string) string {
	if i := strings.LastIndexAny(value, `\/.:`); i >= 0 {
		value = value[i+1:]
	}
	return schema.NameKey(schema.Words(value))
}

// MaxTypes is the largest number of different values in a real type column.
const MaxTypes = 50

func (d *detector) pair(t *schema.Table, id, typ int, subject []string) (Finding, bool) {
	f := Finding{Child: t, Cols: []int{id, typ}, Pair: true, Status: Unknown}
	kind := t.Columns[id].Kind
	var typed []Target
	for _, target := range d.typed {
		if target.Table.Columns[target.Cols[0]].Kind == kind && target.Table != t {
			typed = append(typed, target)
		}
	}
	named, _ := d.tables(t, subject)
	for _, target := range typed {
		if slices.Contains(named, target.Table) {
			f.Status, f.Targets = Clear, []Target{target}
			return f, true
		}
	}

	values := d.values(t, typ)
	if len(values) > MaxTypes {
		return f, false // Too many kinds. This is some other text.
	}
	if len(values) == 0 {
		switch {
		case len(typed) > 0:
			f.Targets, f.Status, f.Note = typed, Likely, "a guess, there are no rows that show the types"
			if len(typed) > 1 {
				f.Status = Ambiguous
			}
			return f, true
		case len(named) > 0:
			return f, false // Look at the id alone.
		}
		f.Note = "the types are not known"
		return f, true
	}

	// One table with a type column that knows these types?
	for _, target := range typed {
		known := d.values(target.Table, target.Cols[1])
		if slices.ContainsFunc(values, func(v string) bool { return slices.Contains(known, v) }) {
			f.Targets = append(f.Targets, target)
			for _, v := range values {
				if !slices.Contains(known, v) {
					f.unmapped(v)
				}
			}
		}
	}
	if len(f.Targets) > 0 {
		f.Status = Clear
		if len(f.Targets) > 1 {
			f.Status = Ambiguous
		} else if f.Note != "" || len(f.Unmapped) > 0 {
			f.Status = Likely
		}
		return f, true
	}

	// Otherwise each type is the name of a table.
	f.Types = map[string]*schema.Table{}
	for _, v := range values {
		found := slices.DeleteFunc(slices.Clone(d.byName[className(v)]), func(p *schema.Table) bool {
			return len(p.Key) != 1 || p.Columns[p.Key[0]].Kind != kind
		})
		if len(found) != 1 || !schema.LooksLikeTypeName(v) {
			f.unmapped(v)
			continue
		}
		f.Types[v] = found[0]
		if !slices.ContainsFunc(f.Targets, func(t Target) bool { return t.Table == found[0] }) {
			f.Targets = append(f.Targets, Target{found[0], found[0].Key})
		}
	}
	switch {
	case len(f.Types) == 0:
		f.Types = nil
	case len(f.Unmapped) == 0 && f.Note == "":
		f.Status = Clear
	default:
		f.Status = Likely
	}
	return f, true
}

// unmapped remembers a type value without a table, and prints it only if it
// looks like a type name.
func (f *Finding) unmapped(value string) {
	if schema.LooksLikeTypeName(value) {
		f.Unmapped = append(f.Unmapped, value)
		slices.Sort(f.Unmapped)
		return
	}
	f.Note = "some values do not look like type names and are not shown"
}

// Draft returns c plus an entry for every finding that is clear or likely. It is
// meant for a person to edit.
func (c Config) Draft(findings []Finding) Config {
	c.ForeignKeys, c.Polymorphic = slices.Clone(c.ForeignKeys), slices.Clone(c.Polymorphic)
	for _, f := range findings {
		if f.Status != Clear && f.Status != Likely {
			continue
		}
		names := f.Child.ColumnNames(f.Cols)
		if f.Types != nil {
			p := Polymorphic{Table: f.Child.Name, IDColumn: names[0], TypeColumn: names[1], Types: map[string]string{}}
			for value, t := range f.Types {
				p.Types[value] = t.Name
			}
			c.Polymorphic = append(c.Polymorphic, p)
			continue
		}
		to := f.Targets[0]
		c.ForeignKeys = append(c.ForeignKeys, ForeignKey{
			Table: f.Child.Name, Columns: names[:len(to.Cols)],
			References: Reference{Table: to.Table.Name, Columns: to.Table.ColumnNames(to.Cols)},
		})
	}
	return c
}

// Evidence is the result of looking up some values of a finding in a target.
type Evidence struct{ Found, Checked int }

// Weigh adds what the data says. A name can fit by accident, so a guess that
// most values contradict is not put into a draft.
func (f *Finding) Weigh(evidence []Evidence) {
	var parts []string
	for i, e := range evidence {
		if e.Checked == 0 {
			continue
		}
		f.Found, f.Checked = f.Found+e.Found, f.Checked+e.Checked
		parts = append(parts, fmt.Sprintf("%d of %d sampled values exist in %s", e.Found, e.Checked, f.Targets[i].Table.Name))
		if len(evidence) == 1 && e.Found*2 < e.Checked {
			f.Status = Doubtful
		}
	}
	text := strings.Join(parts, ", ")
	switch {
	case text == "" && f.Note == "":
		f.Note = "nothing in the data to compare"
	case text != "" && f.Note != "":
		f.Note = text + "; " + f.Note
	case text != "":
		f.Note = text
	}
}
