package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Querier is the part of database/sql that Load needs.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Load reads tables, keys and foreign keys of one database from
// information_schema.
func Load(ctx context.Context, q Querier, database string) (*Schema, error) {
	s := &Schema{Tables: map[string]*Table{}}
	steps := []struct {
		name string
		run  func(context.Context, Querier, string, *Schema) error
	}{
		{"tables", loadTables},
		{"columns", loadColumns},
		{"keys", loadKeys},
		{"foreign keys", loadForeignKeys},
		{"triggers", loadTriggers},
		{"check constraints", loadChecks},
	}
	for _, step := range steps {
		if err := step.run(ctx, q, database, s); err != nil {
			return nil, fmt.Errorf("read %s: %w", step.name, err)
		}
	}
	if len(s.Tables) == 0 {
		return nil, errors.New("the database has no tables that this user can read")
	}
	return s, nil
}

func query(ctx context.Context, q Querier, text, database string, scan func(*sql.Rows) error) (err error) {
	rows, err := q.QueryContext(ctx, text, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func loadTables(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT TABLE_NAME, COALESCE(ENGINE, '') FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'`
	return query(ctx, q, text, database, func(rows *sql.Rows) error {
		t := &Table{}
		if err := rows.Scan(&t.Name, &t.Engine); err != nil {
			return err
		}
		s.Tables[t.Name] = t
		return nil
	})
}

func loadColumns(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE, IS_NULLABLE = 'YES',
			COALESCE(GENERATION_EXPRESSION, ''),
			COALESCE(NUMERIC_PRECISION, 0), COALESCE(NUMERIC_SCALE, 0),
			COLUMN_TYPE, COALESCE(CHARACTER_MAXIMUM_LENGTH, 0),
			COALESCE(c.CHARACTER_SET_NAME, ''), COALESCE(c.COLLATION_NAME, ''),
			COALESCE(PAD_ATTRIBUTE = 'PAD SPACE', FALSE)
		FROM information_schema.COLUMNS c
		LEFT JOIN information_schema.COLLATIONS l ON l.COLLATION_NAME = c.COLLATION_NAME
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, ORDINAL_POSITION`
	return query(ctx, q, text, database, func(rows *sql.Rows) error {
		var table, columnType string
		var c Column
		err := rows.Scan(&table, &c.Name, &c.DataType, &c.Nullable, &c.Expr, &c.Precision, &c.Scale,
			&columnType, &c.Length, &c.Charset, &c.Collation, &c.PadSpace)
		if err != nil {
			return err
		}
		c.Kind = KindOf(c.DataType)
		c.Expr = unescape(c.Expr)
		c.Generated = c.Expr != ""
		c.Unsigned = strings.Contains(columnType, "unsigned")
		if c.Kind == KindBit {
			c.Length = c.Precision
		}
		c.Boolean = strings.HasPrefix(columnType, "tinyint(1)") || columnType == "bit(1)"
		if strings.EqualFold(c.DataType, "enum") {
			c.Enum = parseEnum(columnType)
		}
		if t, ok := s.Tables[table]; ok {
			t.Columns = append(t.Columns, c)
		}
		return nil
	})
}

// loadKeys picks the identity key of each table: the primary key, or else the
// smallest unique index that has only whole NOT NULL columns.
func loadKeys(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT TABLE_NAME, INDEX_NAME, COLUMN_NAME, COALESCE(SUB_PART, 0), COALESCE(EXPRESSION, '')
		FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND NON_UNIQUE = 0
		ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`
	type index struct {
		name   string
		cols   []int
		usable bool
	}
	indexes := map[*Table][]*index{}
	err := query(ctx, q, text, database, func(rows *sql.Rows) error {
		var table, name string
		var column sql.NullString // NULL for an index on an expression.
		var prefix int
		var expr string
		if err := rows.Scan(&table, &name, &column, &prefix, &expr); err != nil {
			return err
		}
		t, ok := s.Tables[table]
		if !ok {
			return nil
		}
		list := indexes[t]
		if len(list) == 0 || list[len(list)-1].name != name {
			list = append(list, &index{name: name, usable: true})
			indexes[t] = list
			t.Uniques = append(t.Uniques, Index{Name: name})
		}
		idx := list[len(list)-1]
		pos, found := t.ColumnIndex(column.String)
		unique := &t.Uniques[len(t.Uniques)-1]
		unique.Parts = append(unique.Parts, IndexPart{Col: pos, Prefix: prefix, Expr: unescape(expr)})
		if !column.Valid || !found {
			idx.usable = false
			return nil
		}
		if name != "PRIMARY" && (prefix > 0 || t.Columns[pos].Nullable) {
			idx.usable = false
		}
		idx.cols = append(idx.cols, pos)
		return nil
	})
	if err != nil {
		return err
	}
	for t, list := range indexes {
		for _, idx := range list {
			switch {
			case !idx.usable:
			case idx.name == "PRIMARY":
				t.Key, t.KeySource = idx.cols, KeyPrimary
			case t.KeySource == KeyNone, t.KeySource == KeyUnique && len(idx.cols) < len(t.Key):
				t.Key, t.KeySource = idx.cols, KeyUnique
			}
		}
	}
	return nil
}

func loadForeignKeys(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT TABLE_NAME, CONSTRAINT_NAME, COLUMN_NAME,
			REFERENCED_TABLE_SCHEMA, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
		FROM information_schema.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = ? AND REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION`
	type fk struct {
		child, name, parentDB, parent string
		childCols, parentCols         []string
	}
	var fks []*fk
	err := query(ctx, q, text, database, func(rows *sql.Rows) error {
		var f fk
		var childCol, parentCol string
		if err := rows.Scan(&f.child, &f.name, &childCol, &f.parentDB, &f.parent, &parentCol); err != nil {
			return err
		}
		if n := len(fks); n == 0 || fks[n-1].child != f.child || fks[n-1].name != f.name {
			fks = append(fks, &f)
		}
		last := fks[len(fks)-1]
		last.childCols = append(last.childCols, childCol)
		last.parentCols = append(last.parentCols, parentCol)
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range fks {
		child, ok := s.Tables[f.child]
		if !ok {
			continue
		}
		childCols, err := resolve(child, f.childCols)
		if err != nil {
			return err
		}
		parent, ok := s.Table(f.parent)
		if f.parentDB != database || !ok {
			child.Unfollowable = append(child.Unfollowable, Unfollowable{
				Name: f.name, Cols: childCols, Target: f.parentDB + "." + f.parent,
			})
			continue
		}
		parentCols, err := resolve(parent, f.parentCols)
		if err != nil {
			return err
		}
		s.Relations = append(s.Relations, &Relation{
			Name: f.name, Child: child, ChildCols: childCols, Parent: parent, ParentCols: parentCols,
		})
	}
	return nil
}

func resolve(t *Table, names []string) ([]int, error) {
	out := make([]int, len(names))
	for i, n := range names {
		pos, ok := t.ColumnIndex(n)
		if !ok {
			return nil, fmt.Errorf("column %s.%s is not visible to this user", t.Name, n)
		}
		out[i] = pos
	}
	return out, nil
}

func loadTriggers(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT EVENT_OBJECT_TABLE, EVENT_MANIPULATION FROM information_schema.TRIGGERS
		WHERE EVENT_OBJECT_SCHEMA = ?`
	return query(ctx, q, text, database, func(rows *sql.Rows) error {
		var table, event string
		if err := rows.Scan(&table, &event); err != nil {
			return err
		}
		if t, ok := s.Tables[table]; ok && event == "INSERT" {
			t.HasInsertTrigger = true
		} else if ok && event == "UPDATE" {
			t.HasUpdateTrigger = true
		}
		return nil
	})
}

func loadChecks(ctx context.Context, q Querier, database string, s *Schema) error {
	const text = `SELECT t.TABLE_NAME, c.CONSTRAINT_NAME, c.CHECK_CLAUSE
		FROM information_schema.CHECK_CONSTRAINTS c
		JOIN information_schema.TABLE_CONSTRAINTS t ON t.CONSTRAINT_SCHEMA = c.CONSTRAINT_SCHEMA
			AND t.CONSTRAINT_NAME = c.CONSTRAINT_NAME AND t.CONSTRAINT_TYPE = 'CHECK'
		WHERE c.CONSTRAINT_SCHEMA = ? AND t.ENFORCED = 'YES'
		ORDER BY t.TABLE_NAME, c.CONSTRAINT_NAME`
	return query(ctx, q, text, database, func(rows *sql.Rows) error {
		var table string
		var c Check
		if err := rows.Scan(&table, &c.Name, &c.Expr); err != nil {
			return err
		}
		c.Expr = unescape(c.Expr)
		if t, ok := s.Tables[table]; ok {
			t.Checks = append(t.Checks, c)
		}
		return nil
	})
}

// unescape undoes the extra escaping of expressions in information_schema.
func unescape(expr string) string {
	return strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(expr)
}

// parseEnum reads the values from a column type such as enum('a','b”c').
func parseEnum(columnType string) []string {
	var out []string
	_, rest, _ := strings.Cut(columnType, "(")
	for {
		_, body, ok := strings.Cut(rest, "'")
		if !ok {
			return out
		}
		var value strings.Builder
		for {
			part, after, found := strings.Cut(body, "'")
			value.WriteString(part)
			body = after
			if !found || !strings.HasPrefix(body, "'") {
				break
			}
			value.WriteByte('\'') // A doubled quote.
			body = body[1:]
		}
		out = append(out, value.String())
		rest = body
	}
}

// TableNames returns all table names in order.
func (s *Schema) TableNames() []string {
	out := make([]string, 0, len(s.Tables))
	for n := range s.Tables {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}
