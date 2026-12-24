// Package policy holds the reviewed decision for every column.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"

	"github.com/itsumeshp/rowpull/internal/mask"
)

// Version is the only supported file version.
const Version = 1

// Policy maps table and column names to decisions. Names must match the schema
// exactly, also in case: a near match is an error and never a guess.
type Policy struct {
	Tables map[string]map[string]mask.Decision
	// Columns holds rules: one decision for a column name in all listed tables.
	Columns map[string]mask.Decision
}

// New returns an empty policy.
func New() *Policy {
	return &Policy{Tables: map[string]map[string]mask.Decision{}, Columns: map[string]mask.Decision{}}
}

// Decision returns the entry that a table has for a column. It ignores rules.
func (p *Policy) Decision(table, column string) (mask.Decision, bool) {
	d, ok := p.Tables[table][column]
	return d, ok
}

func (p *Policy) set(table, column string, d mask.Decision) {
	if p.Tables[table] == nil {
		p.Tables[table] = map[string]mask.Decision{}
	}
	p.Tables[table][column] = d
}

// field is one member of a JSON object.
type field struct {
	name  string
	value any // string, json.Number, bool, nil, []field or []any.
}

// Parse reads a policy file. It walks the JSON tokens itself, because
// encoding/json silently accepts repeated keys and keys in another case. Both
// could hide a wrong decision.
func Parse(data []byte) (*Policy, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	root, err := readValue(dec, "")
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is extra content after the policy object")
	}
	fields, ok := root.([]field)
	if !ok {
		return nil, errors.New("the policy must be a JSON object")
	}
	p := New()
	versionSeen, tablesSeen := false, false
	for _, f := range fields {
		switch f.name {
		case "version":
			versionSeen = true
			if f.value != json.Number(strconv.Itoa(Version)) {
				return nil, fmt.Errorf("version must be %d", Version)
			}
		case "tables":
			tablesSeen = true
			if err := p.readTables(f.value); err != nil {
				return nil, err
			}
		case "columns":
			if err := p.readRules(f.value); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unknown field %q", f.name)
		}
	}
	if !versionSeen || !tablesSeen {
		return nil, errors.New(`the fields "version" and "tables" are required`)
	}
	return p, nil
}

func (p *Policy) readRules(value any) error {
	rules, ok := value.([]field)
	if !ok {
		return errors.New(`"columns" must be an object of column names`)
	}
	for _, r := range rules {
		d, err := readDecision(r.value)
		if err != nil {
			return fmt.Errorf("columns.%s: %w", r.name, err)
		}
		if d.AllowLeftovers {
			return fmt.Errorf("columns.%s: a rule cannot allow leftovers, give the column its own entry in its table", r.name)
		}
		p.Columns[r.name] = d
	}
	return nil
}

func (p *Policy) readTables(value any) error {
	tables, ok := value.([]field)
	if !ok {
		return errors.New(`"tables" must be an object`)
	}
	for _, t := range tables {
		columns, ok := t.value.([]field)
		if !ok {
			return fmt.Errorf("table %q must be an object of columns", t.name)
		}
		p.Tables[t.name] = map[string]mask.Decision{}
		for _, c := range columns {
			d, err := readDecision(c.value)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", t.name, c.name, err)
			}
			p.set(t.name, c.name, d)
		}
	}
	return nil
}

// readDecision accepts "action", or an object for actions with parameters.
func readDecision(value any) (mask.Decision, error) {
	var d mask.Decision
	fields, isObject := value.([]field)
	if !isObject {
		name, ok := value.(string)
		if !ok {
			return d, errors.New("the decision must be an action name or an object")
		}
		fields = []field{{"action", name}}
	}
	seen := map[string]bool{}
	for _, f := range fields {
		seen[f.name] = true
		switch f.name {
		case "action":
			name, ok := f.value.(string)
			if !ok || !mask.Action(name).Known() {
				return d, fmt.Errorf("unknown action %q", fmt.Sprint(f.value))
			}
			d.Action = mask.Action(name)
		case "value":
			text, ok := f.value.(string)
			if !ok {
				return d, errors.New(`"value" must be a string, also for numbers`)
			}
			d.Value = text
		case "max_days":
			number, ok := f.value.(json.Number)
			days, err := strconv.Atoi(string(number))
			if !ok || err != nil {
				return d, errors.New(`"max_days" must be a whole number`)
			}
			d.MaxDays = days
		case "allow_leftovers":
			allow, ok := f.value.(bool)
			if !ok {
				return d, errors.New(`"allow_leftovers" must be true or false`)
			}
			d.AllowLeftovers = allow
		case "personal":
			personal, ok := f.value.(bool)
			if !ok {
				return d, errors.New(`"personal" must be true or false`)
			}
			d.Personal = personal
		default:
			return d, fmt.Errorf("unknown field %q", f.name)
		}
	}
	if !seen["action"] {
		return d, errors.New(`"action" is missing`)
	}
	if seen["value"] != (d.Action == mask.Fixed) {
		return d, errors.New(`"value" is required for fixed and not allowed for other actions`)
	}
	if seen["max_days"] && d.Action != mask.DateShift {
		return d, errors.New(`"max_days" is only allowed for date_shift`)
	}
	if seen["allow_leftovers"] && d.Action != mask.Keep {
		return d, errors.New(`"allow_leftovers" is only allowed for keep`)
	}
	if seen["personal"] && d.Action != mask.Keep {
		return d, errors.New(`"personal" is only allowed for keep`)
	}
	if d.Action == mask.DateShift && !seen["max_days"] {
		d.MaxDays = mask.DefaultShiftDays
	}
	return d, nil
}

// readValue reads one JSON value. Errors name keys but never values.
func readValue(dec *json.Decoder, path string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid JSON near byte %d", dec.InputOffset())
	}
	switch tok {
	case json.Delim('{'):
		fields := []field{}
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("invalid JSON near byte %d", dec.InputOffset())
			}
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("invalid JSON near byte %d", dec.InputOffset())
			}
			if seen[name] {
				return nil, fmt.Errorf("duplicate key %q", path+name)
			}
			seen[name] = true
			value, err := readValue(dec, path+name+".")
			if err != nil {
				return nil, err
			}
			fields = append(fields, field{name, value})
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("invalid JSON near byte %d", dec.InputOffset())
		}
		return fields, nil
	case json.Delim('['):
		return nil, fmt.Errorf("a list is not allowed near byte %d", dec.InputOffset())
	}
	return tok, nil
}

// Format writes the policy as JSON with sorted tables and columns, so that a
// change shows up as a small diff in code review.
func (p *Policy) Format() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{\n  \"version\": " + strconv.Itoa(Version) + ",\n")
	if len(p.Columns) > 0 {
		b.WriteString("  \"columns\": {")
		for i, column := range sortedKeys(p.Columns) {
			separate(&b, i, "\n    ")
			if err := errors.Join(quote(&b, column), writeDecision(&b, p.Columns[column])); err != nil {
				return nil, err
			}
		}
		b.WriteString("\n  },\n")
	}
	b.WriteString("  \"tables\": {")
	for i, table := range sortedKeys(p.Tables) {
		separate(&b, i, "\n    ")
		if err := quote(&b, table); err != nil {
			return nil, err
		}
		columns := p.Tables[table]
		if len(columns) == 0 {
			b.WriteString(": {}") // Listed, and all columns are left to rules.
			continue
		}
		b.WriteString(": {")
		for j, column := range sortedKeys(columns) {
			separate(&b, j, "\n      ")
			if err := errors.Join(quote(&b, column), writeDecision(&b, columns[column])); err != nil {
				return nil, err
			}
		}
		b.WriteString("\n    }")
	}
	b.WriteString("\n  }\n}\n")
	return b.Bytes(), nil
}

func writeDecision(b *bytes.Buffer, d mask.Decision) error {
	b.WriteString(": ")
	switch d.Action {
	case mask.Keep:
		if d == d.Plain() {
			return quote(b, string(d.Action))
		}
		b.WriteString(`{"action": "keep"`)
		if d.AllowLeftovers {
			b.WriteString(`, "allow_leftovers": true`)
		}
		if d.Personal {
			b.WriteString(`, "personal": true`)
		}
		b.WriteString("}")
		return nil
	case mask.Fixed:
		b.WriteString(`{"action": "fixed", "value": `)
		if err := quote(b, d.Value); err != nil {
			return err
		}
		b.WriteString("}")
		return nil
	case mask.DateShift:
		_, err := fmt.Fprintf(b, `{"action": "date_shift", "max_days": %d}`, d.MaxDays)
		return err
	default:
		return quote(b, string(d.Action))
	}
}

func separate(b *bytes.Buffer, i int, indent string) {
	if i > 0 {
		b.WriteByte(',')
	}
	b.WriteString(indent)
}

func quote(b *bytes.Buffer, s string) error {
	text, err := json.Marshal(s)
	b.Write(text)
	return err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
