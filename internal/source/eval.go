package source

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
)

const rowNumber = "`rowpull row number`"

// CheckReadable fails when some column of a table cannot be read, because such
// columns would be missing from the schema without any sign of it.
func (s *Snapshot) CheckReadable(ctx context.Context, sc *schema.Schema) error {
	for _, name := range sc.TableNames() {
		if err := s.checkReadable(ctx, sc.Tables[name]); err != nil {
			return fmt.Errorf("table %s: %w", name, s.clean(err))
		}
	}
	return nil
}

// Eval computes SQL expressions over rows that exist only in memory. Each row
// holds values for cols, and the expressions may name those columns. MySQL gets
// the values as typed parameters, so collations and functions behave exactly as
// they will when the slice is loaded. No table is read.
//
// The values can show up in the query log of the server. Callers must not pass
// an original value of a masked column.
func (s *Snapshot) Eval(ctx context.Context, t *schema.Table, cols []int, rows [][]schema.Value, exprs []string) ([][]schema.Value, error) {
	if len(cols) == 0 || len(exprs) == 0 {
		return nil, errors.New("nothing to evaluate")
	}
	var params strings.Builder
	for _, c := range cols {
		params.WriteString(", " + typedParam(t.Columns[c]) + " AS " + schema.QuoteIdent(t.Columns[c].Name))
	}
	size := min(batchSize, max(1, maxPlaceholders/len(cols)))
	out := make([][]schema.Value, 0, len(rows))
	for start := 0; start < len(rows); start += size {
		var parts []string
		var args []any
		batch := rows[start:min(start+size, len(rows))]
		for i, row := range batch {
			parts = append(parts, "SELECT "+strconv.Itoa(i)+" AS "+rowNumber+params.String())
			for j, c := range cols {
				if !row[j].Valid {
					args = append(args, nil)
					continue
				}
				arg, ok := bindAny(t.Columns[c], row[j])
				if !ok {
					return nil, fmt.Errorf("a value does not fit column %s.%s", t.Name, t.Columns[c].Name)
				}
				args = append(args, arg)
			}
		}
		text := "SELECT " + strings.Join(exprs, ", ") + " FROM (" + strings.Join(parts, " UNION ALL ") + ") AS t ORDER BY " + rowNumber
		got, err := s.evalBatch(ctx, text, args, len(exprs))
		if err != nil {
			return nil, s.clean(err)
		}
		if len(got) != len(batch) {
			return nil, fmt.Errorf("got %d results for %d rows", len(got), len(batch))
		}
		out = append(out, got...)
	}
	return out, nil
}

func (s *Snapshot) evalBatch(ctx context.Context, text string, args []any, width int) (out [][]schema.Value, err error) {
	rows, err := s.conn.QueryContext(ctx, text, args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	raw := make([][]byte, width)
	dest := make([]any, width)
	for i := range raw {
		dest[i] = &raw[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make([]schema.Value, width)
		for i, b := range raw {
			if b != nil {
				row[i] = schema.Text(string(b))
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// typedParam returns a placeholder that has the type of the column.
func typedParam(c schema.Column) string {
	switch c.Kind {
	case schema.KindString:
		// Names come from information_schema and consist of [a-z0-9_] only.
		return "CONVERT(? USING " + c.Charset + ") COLLATE " + c.Collation
	case schema.KindInt:
		if c.Unsigned || c.DataType == "year" {
			return "CAST(? AS UNSIGNED)"
		}
		return "CAST(? AS SIGNED)"
	case schema.KindBit:
		return "CAST(? AS UNSIGNED)"
	case schema.KindFloat:
		return "CAST(? AS DOUBLE)"
	case schema.KindJSON:
		return "CAST(? AS JSON)"
	case schema.KindBinary, schema.KindGeometry:
		return "UNHEX(?)"
	case schema.KindTemporal:
		switch c.DataType {
		case "date":
			return "CAST(? AS DATE)"
		case "time":
			return "CAST(? AS TIME(6))"
		}
		return "CAST(? AS DATETIME(6))"
	default:
		return placeholder(c)
	}
}

// bindAny is bind for columns that can never be keys as well.
func bindAny(c schema.Column, v schema.Value) (any, bool) {
	switch c.Kind {
	case schema.KindJSON:
		return v.Data, true
	case schema.KindGeometry:
		return fmt.Sprintf("%X", v.Data), true
	default:
		return bind(c, v)
	}
}
