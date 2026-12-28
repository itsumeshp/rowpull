// Package schema describes tables, keys and relations of a MySQL database.
package schema

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Kind groups MySQL data types by how their values are read, bound and written.
type Kind int

// Supported kinds. KindUnsupported marks types that rowpull cannot copy exactly.
const (
	KindUnsupported Kind = iota
	KindInt
	KindDecimal
	KindFloat
	KindBit
	KindString
	KindTemporal
	KindBinary
	KindJSON
	KindGeometry
)

// KindOf maps an information_schema DATA_TYPE to a Kind.
func KindOf(dataType string) Kind {
	switch strings.ToLower(dataType) {
	case "tinyint", "smallint", "mediumint", "int", "bigint", "year":
		return KindInt
	case "decimal", "numeric":
		return KindDecimal
	case "float", "double":
		return KindFloat
	case "bit":
		return KindBit
	case "char", "varchar", "tinytext", "text", "mediumtext", "longtext", "enum", "set":
		return KindString
	case "date", "time", "datetime", "timestamp":
		return KindTemporal
	case "binary", "varbinary", "tinyblob", "blob", "mediumblob", "longblob":
		return KindBinary
	case "json":
		return KindJSON
	case "geometry", "point", "linestring", "polygon", "multipoint", "multilinestring",
		"multipolygon", "geometrycollection", "geomcollection":
		return KindGeometry
	default:
		return KindUnsupported
	}
}

// Value is one column value in a canonical text or raw byte form.
// The zero Value is NULL. Values are comparable.
type Value struct {
	Valid bool
	Data  string
}

// Text returns a non-NULL value.
func Text(s string) Value { return Value{Valid: true, Data: s} }

// Row holds one value per column, in Table.Columns order, followed by one value
// per expression in Table.Derived.
type Row []Value

// Pick returns the values at the given column positions.
func (r Row) Pick(cols []int) []Value {
	out := make([]Value, len(cols))
	for i, c := range cols {
		out[i] = r[c]
	}
	return out
}

// HasNull reports whether any value is NULL.
func HasNull(values []Value) bool {
	return slices.ContainsFunc(values, func(v Value) bool { return !v.Valid })
}

// KeyString encodes values so that different lists never give the same string.
func KeyString(values []Value) string {
	var b strings.Builder
	for _, v := range values {
		if !v.Valid {
			b.WriteString("n;")
			continue
		}
		b.WriteString(strconv.Itoa(len(v.Data)))
		b.WriteByte(':')
		b.WriteString(v.Data)
	}
	return b.String()
}

// Column is one table column.
type Column struct {
	Name      string
	DataType  string
	Kind      Kind
	Nullable  bool
	Generated bool
	Precision int // DECIMAL only.
	Scale     int // DECIMAL only.
	Unsigned  bool
	Boolean   bool // TINYINT(1) or BIT(1), which is how MySQL stores yes and no.

	// Length is the size in characters, or in bytes for TEXT, BLOB and binary
	// types. It is the number of bits for BIT.
	Length    int
	Charset   string // Text types only.
	Collation string // Text types only.
	PadSpace  bool   // The collation ignores trailing spaces.
	Enum      []string
	Expr      string // Generated columns only.
}

// Index is a unique index.
type Index struct {
	Name  string
	Parts []IndexPart
}

// IndexPart is a column, or an expression when Expr is not empty.
type IndexPart struct {
	Col    int
	Prefix int // Indexed length, or 0 for the whole column.
	Expr   string
}

// Check is an enforced CHECK constraint.
type Check struct {
	Name string
	Expr string
}

// KeySource says where the row identity of a table comes from.
type KeySource int

// Row identity sources, from best to worst.
const (
	KeyNone    KeySource = iota // Whole row content is the identity.
	KeyUnique                   // A unique index with only NOT NULL columns.
	KeyPrimary                  // The primary key.
)

// Table is one base table.
type Table struct {
	Name      string
	Engine    string
	Columns   []Column
	Key       []int // Column positions of the identity key, empty for KeyNone.
	KeySource KeySource
	Uniques   []Index // Every unique index, the primary key included.
	Checks    []Check
	// Derived lists SQL expressions over the columns that the source computes
	// while it reads a row. Masking asks for sort keys this way, so that it never
	// has to send a value back. The results are never exported.
	Derived []string
	// Unfollowable lists foreign keys whose parent table cannot be read here.
	Unfollowable []Unfollowable
	// HasInsertTrigger is set when an INSERT trigger is visible on the table.
	HasInsertTrigger bool
	// HasUpdateTrigger is the same for UPDATE.
	HasUpdateTrigger bool
}

// Unfollowable is a foreign key to another database or to a hidden table.
type Unfollowable struct {
	Name   string
	Cols   []int
	Target string
}

// ColumnIndex returns the position of a column, matching case-insensitively
// as MySQL does.
func (t *Table) ColumnIndex(name string) (int, bool) {
	for i, c := range t.Columns {
		if strings.EqualFold(c.Name, name) {
			return i, true
		}
	}
	return 0, false
}

// ColumnNames returns the names at the given positions.
func (t *Table) ColumnNames(cols []int) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = t.Columns[c].Name
	}
	return out
}

// Expand replaces generated columns in an expression by their own expressions,
// until only stored columns are left. Bound the passes by the column count so a
// cyclic test table cannot loop forever.
func (t *Table) Expand(expr string) string {
	for range len(t.Columns) {
		var b strings.Builder
		last := 0
		scanIdents(expr, func(start, end int, name string) {
			if i, ok := t.ColumnIndex(name); ok && t.Columns[i].Generated {
				b.WriteString(expr[last:start])
				b.WriteByte('(')
				b.WriteString(t.Columns[i].Expr)
				b.WriteByte(')')
				last = end
			}
		})
		if last == 0 {
			break
		}
		b.WriteString(expr[last:])
		expr = b.String()
	}
	return expr
}

// ColumnsIn returns the stored columns that an expanded expression mentions.
func (t *Table) ColumnsIn(expr string) []int {
	var out []int
	seen := make([]bool, len(t.Columns))
	scanIdents(expr, func(_, _ int, name string) {
		if i, ok := t.ColumnIndex(name); ok && !t.Columns[i].Generated && !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
	})
	slices.Sort(out)
	return out
}

// scanIdents calls visit for each backtick-quoted identifier in expr, skipping
// single- and double-quoted string literals. start and end are the byte offsets
// of the quoted identifier including its backticks.
func scanIdents(expr string, visit func(start, end int, name string)) {
	for i := 0; i < len(expr); {
		switch expr[i] {
		case '\'', '"':
			quote := expr[i]
			i++
			for i < len(expr) {
				if expr[i] == '\\' {
					i += 2
					continue
				}
				if expr[i] == quote {
					i++
					if i < len(expr) && expr[i] == quote {
						i++
						continue
					}
					break
				}
				i++
			}
		case '`':
			start := i
			i++
			var name strings.Builder
			closed := false
			for i < len(expr) {
				if expr[i] == '`' {
					i++
					if i < len(expr) && expr[i] == '`' {
						name.WriteByte('`')
						i++
						continue
					}
					closed = true
					break
				}
				name.WriteByte(expr[i])
				i++
			}
			if closed {
				visit(start, i, name.String())
			}
		default:
			i++
		}
	}
}

// Relation is a reference from child columns to parent columns.
type Relation struct {
	Name       string
	Virtual    bool // Comes from the relations file, not from the database.
	Child      *Table
	ChildCols  []int
	Parent     *Table
	ParentCols []int
	// TypeCol and TypeValues are set for polymorphic relations only. The
	// relation applies when the child's TypeCol has one of TypeValues.
	TypeCol    int
	TypeValues []string
}

// Polymorphic reports whether the relation depends on a type column.
func (r *Relation) Polymorphic() bool { return len(r.TypeValues) > 0 }

// Label describes the relation without any row value.
func (r *Relation) Label() string {
	return fmt.Sprintf("%s(%s) -> %s(%s)",
		r.Child.Name, strings.Join(r.Child.ColumnNames(r.ChildCols), ", "),
		r.Parent.Name, strings.Join(r.Parent.ColumnNames(r.ParentCols), ", "))
}

// Morph describes one polymorphic column pair and the type values it knows.
type Morph struct {
	Table   *Table
	TypeCol int
	IDCol   int
	Types   map[string]*Table
}

// Lookup finds the table for a type value. An exact match wins. Otherwise
// case is ignored, because the usual MySQL collations ignore it as well.
func (m *Morph) Lookup(typeValue string) (*Table, bool) {
	if t, ok := m.Types[typeValue]; ok {
		return t, true
	}
	for k, t := range m.Types {
		if strings.EqualFold(k, typeValue) {
			return t, true
		}
	}
	return nil, false
}

// Schema is the full set of tables and relations.
type Schema struct {
	Tables    map[string]*Table
	Relations []*Relation
	Morphs    []*Morph
}

// Table finds a table by name. It falls back to a case-insensitive match when
// that match is unique.
func (s *Schema) Table(name string) (*Table, bool) {
	if t, ok := s.Tables[name]; ok {
		return t, true
	}
	var found *Table
	for n, t := range s.Tables {
		if strings.EqualFold(n, name) {
			if found != nil {
				return nil, false
			}
			found = t
		}
	}
	return found, found != nil
}

// QuoteIdent quotes a MySQL identifier.
func QuoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}
