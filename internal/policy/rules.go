package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// A rule gives one decision to a column name in every table that the policy
// lists. It is made for names such as created_at, and it fails closed:
//
//   - An entry of a table always wins.
//   - It does not reach a table that the policy does not list. A new table blocks
//     until 'policy init' has added it, so somebody sees it in a diff.
//   - A keep rule does not cover a column that 'policy init' would mask, nor a
//     column with another kind of type than most columns of that name.

// outcome is what the policy says about one column.
type outcome struct {
	decision mask.Decision
	decided  bool
	rule     bool   // The decision comes from a rule.
	refused  string // Why a rule that matches does not cover the column.
}

// resolve returns the outcome for every column that has an entry or a rule.
func (p *Policy) resolve(s *schema.Schema) map[schema.ColumnRef]outcome {
	out := map[schema.ColumnRef]outcome{}
	matched := map[string][]schema.ColumnRef{}
	for _, name := range s.TableNames() {
		t := s.Tables[name]
		for i, c := range t.Columns {
			ref := schema.ColumnRef{Table: t, Col: i}
			if d, ok := p.Decision(name, c.Name); ok {
				out[ref] = outcome{decision: d, decided: true}
				continue
			}
			_, listed := p.Tables[name]
			if _, ok := p.Columns[c.Name]; ok && listed && !c.Generated {
				matched[c.Name] = append(matched[c.Name], ref)
			}
		}
	}
	if len(matched) == 0 {
		return out
	}
	sug := newSuggester(s, mask.Decisions{})
	for name, refs := range matched {
		d := p.Columns[name]
		common, clear := commonFamily(refs)
		for _, ref := range refs {
			o := outcome{decision: d, decided: true, rule: true}
			if d.Action == mask.Keep {
				if would := sug.suggest(ref); would.Masks() {
					o.refused = fmt.Sprintf("'policy init' would suggest %s for it", would.Action)
				} else if !clear || Family(ref.Column()) != common {
					o.refused = fmt.Sprintf("its type %s differs from other columns with this name", ref.Column().DataType)
				}
			}
			if o.refused != "" {
				o.decision, o.decided = mask.Decision{}, false
			}
			out[ref] = o
		}
	}
	return out
}

// Family groups types that hold the same sort of content. An enum is something
// else than free text.
func Family(c schema.Column) string {
	switch {
	case c.Enum != nil:
		return "enum"
	case c.Kind == schema.KindInt, c.Kind == schema.KindDecimal, c.Kind == schema.KindFloat, c.Kind == schema.KindBit:
		return "number"
	}
	return fmt.Sprint(c.Kind)
}

// commonFamily returns the family of more than half of the columns, if any.
func commonFamily(refs []schema.ColumnRef) (string, bool) {
	count := map[string]int{}
	for _, ref := range refs {
		count[Family(ref.Column())]++
	}
	for f, n := range count {
		if n*2 > len(refs) {
			return f, true
		}
	}
	return "", false
}

// Coverage says how many columns a rule decides.
type Coverage struct {
	Column   string
	Decision mask.Decision
	Covered  int
	Own      int // Columns with this name that have their own entry.
	Refused  int // Columns that the rule matches but must not cover.
}

func (c Coverage) String() string {
	text := fmt.Sprintf("rule: %s=%s covers %d column(s)", c.Column, c.Decision.Action, c.Covered)
	if c.Own > 0 {
		text += fmt.Sprintf(", %d with an own entry", c.Own)
	}
	if c.Refused > 0 {
		text += fmt.Sprintf(", %d not covered", c.Refused)
	}
	return text
}

// Coverage lists all rules by name.
func (p *Policy) Coverage(s *schema.Schema) []Coverage {
	out := make([]Coverage, 0, len(p.Columns))
	for _, name := range sortedKeys(p.Columns) {
		out = append(out, Coverage{Column: name, Decision: p.Columns[name]})
	}
	for ref, o := range p.resolve(s) {
		i := slices.IndexFunc(out, func(c Coverage) bool { return c.Column == ref.Column().Name })
		switch {
		case i < 0:
		case o.refused != "":
			out[i].Refused++
		case o.rule:
			out[i].Covered++
		default:
			out[i].Own++
		}
	}
	return out
}

// Leftovers lists the columns that may hold originals of masked columns.
func (p *Policy) Leftovers() []string {
	var out []string
	for _, table := range sortedKeys(p.Tables) {
		for _, column := range sortedKeys(p.Tables[table]) {
			if p.Tables[table][column].AllowLeftovers {
				out = append(out, table+"."+column)
			}
		}
	}
	return out
}

// someTables shortens a list of table names.
func someTables(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
}
