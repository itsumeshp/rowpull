// Package relations loads relations that have no foreign key in the database.
package relations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// Config is the content of the relations file.
type Config struct {
	ForeignKeys []ForeignKey  `json:"foreign_keys,omitempty"`
	Polymorphic []Polymorphic `json:"polymorphic,omitempty"`
	Ignore      []Ignore      `json:"ignore,omitempty"`
}

// Ignore lists columns that look like relations, but that somebody has reviewed
// and that are none, such as the id of a customer at a payment provider.
type Ignore struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
}

// ForeignKey is a plain reference between tables.
type ForeignKey struct {
	Table      string    `json:"table"`
	Columns    []string  `json:"columns"`
	References Reference `json:"references"`
}

// Reference is the parent side of a ForeignKey.
type Reference struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
}

// Polymorphic is a Laravel style relation: the type column says which table
// the id column points to.
type Polymorphic struct {
	Table      string            `json:"table"`
	TypeColumn string            `json:"type_column"`
	IDColumn   string            `json:"id_column"`
	Types      map[string]string `json:"types"`
}

// Parse decodes the relations file and rejects unknown fields.
func Parse(data []byte) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("invalid JSON: extra content after the first object")
	}
	// encoding/json silently accepts repeated keys and keys in another case. Both
	// could hide a relation.
	if err := checkKeys(json.NewDecoder(bytes.NewReader(data)), false); err != nil {
		return Config{}, err
	}
	return c, nil
}

// checkKeys reads one JSON value. free allows any key, as in the map of types.
func checkKeys(dec *json.Decoder, free bool) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return fmt.Errorf("invalid JSON: %w", err)
			}
			name, _ := key.(string)
			if seen[name] {
				return fmt.Errorf("duplicate key %q", name)
			}
			seen[name] = true
			if !free && name != strings.ToLower(name) {
				return fmt.Errorf("unknown field %q", name)
			}
			if err := checkKeys(dec, name == "types"); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for dec.More() {
			if err := checkKeys(dec, false); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // The closing bracket.
	return err
}

// Apply checks the config against the schema and adds its relations.
func (c Config) Apply(s *schema.Schema) error {
	for i, fk := range c.ForeignKeys {
		if err := applyForeignKey(s, fk); err != nil {
			return fmt.Errorf("foreign_keys[%d]: %w", i, err)
		}
	}
	for i, p := range c.Polymorphic {
		if err := applyPolymorphic(s, p); err != nil {
			return fmt.Errorf("polymorphic[%d]: %w", i, err)
		}
	}
	used := usedColumns(s)
	for i, ig := range c.Ignore {
		t, cols, err := columns(s, ig.Table, ig.Columns)
		if err != nil {
			return fmt.Errorf("ignore[%d]: %w", i, err)
		}
		for _, col := range cols {
			if ref := (schema.ColumnRef{Table: t, Col: col}); used[ref] {
				return fmt.Errorf("ignore[%d]: %s is part of a relation, so it cannot be ignored", i, ref)
			}
		}
	}
	return nil
}

// usedColumns returns the columns that some relation explains.
func usedColumns(s *schema.Schema) map[schema.ColumnRef]bool {
	used := map[schema.ColumnRef]bool{}
	for _, r := range s.Relations {
		for _, c := range r.ChildCols {
			used[schema.ColumnRef{Table: r.Child, Col: c}] = true
		}
	}
	for _, m := range s.Morphs {
		used[schema.ColumnRef{Table: m.Table, Col: m.TypeCol}] = true
	}
	for _, t := range s.Tables {
		for _, u := range t.Unfollowable {
			for _, c := range u.Cols {
				used[schema.ColumnRef{Table: t, Col: c}] = true
			}
		}
	}
	return used
}

func applyForeignKey(s *schema.Schema, fk ForeignKey) error {
	child, childCols, err := columns(s, fk.Table, fk.Columns)
	if err != nil {
		return err
	}
	parent, parentCols, err := columns(s, fk.References.Table, fk.References.Columns)
	if err != nil {
		return err
	}
	if len(childCols) != len(parentCols) {
		return fmt.Errorf("%d columns cannot reference %d columns", len(childCols), len(parentCols))
	}
	for _, r := range s.Relations {
		if !r.Polymorphic() && r.Child == child && r.Parent == parent &&
			slices.Equal(r.ChildCols, childCols) && slices.Equal(r.ParentCols, parentCols) {
			return nil // The database already has this foreign key.
		}
	}
	s.Relations = append(s.Relations, &schema.Relation{
		Virtual: true, Child: child, ChildCols: childCols, Parent: parent, ParentCols: parentCols,
	})
	return nil
}

func applyPolymorphic(s *schema.Schema, p Polymorphic) error {
	child, cols, err := columns(s, p.Table, []string{p.TypeColumn, p.IDColumn})
	if err != nil {
		return err
	}
	typeCol, idCol := cols[0], cols[1]
	if k := child.Columns[typeCol].Kind; k != schema.KindString {
		return fmt.Errorf("type column %s.%s is not a text column", child.Name, p.TypeColumn)
	}
	if len(p.Types) == 0 {
		return errors.New("types is empty")
	}
	morph := &schema.Morph{Table: child, TypeCol: typeCol, IDCol: idCol, Types: map[string]*schema.Table{}}
	byParent := map[*schema.Table][]string{}
	for value, name := range p.Types {
		parent, ok := s.Table(name)
		if !ok {
			return fmt.Errorf("unknown table %q for type %q", name, value)
		}
		if len(parent.Key) != 1 {
			return fmt.Errorf("table %s cannot be a polymorphic target, it needs a one column key", parent.Name)
		}
		morph.Types[value] = parent
		byParent[parent] = append(byParent[parent], value)
	}
	s.Morphs = append(s.Morphs, morph)
	for _, name := range s.TableNames() {
		parent := s.Tables[name]
		values, ok := byParent[parent]
		if !ok {
			continue
		}
		slices.Sort(values)
		s.Relations = append(s.Relations, &schema.Relation{
			Virtual: true, Child: child, ChildCols: []int{idCol}, Parent: parent, ParentCols: parent.Key,
			TypeCol: typeCol, TypeValues: values,
		})
	}
	return nil
}

func columns(s *schema.Schema, table string, names []string) (*schema.Table, []int, error) {
	t, ok := s.Table(table)
	if !ok {
		return nil, nil, fmt.Errorf("unknown table %q", table)
	}
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("no columns given for table %s", t.Name)
	}
	cols := make([]int, len(names))
	for i, n := range names {
		pos, ok := t.ColumnIndex(n)
		if !ok {
			return nil, nil, fmt.Errorf("unknown column %q in table %s", n, t.Name)
		}
		cols[i] = pos
	}
	return t, cols, nil
}
