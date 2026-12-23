package source

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/internal/schema"
)

// ErrTooSlow means that a query was stopped because it took too long.
var ErrTooSlow = errors.New("the query took too long and was stopped")

// Distinct returns up to limit different values of a text column, without NULL
// and empty text. MySQL stops the query after the given time. The values are row
// data: a caller must check them before it prints any.
func (s *Snapshot) Distinct(ctx context.Context, t *schema.Table, col, limit int, timeout time.Duration) (out []string, err error) {
	ref := columnRef(t.Columns[col])
	rows, err := s.conn.QueryContext(ctx, "SELECT "+timeHint(timeout)+" DISTINCT "+ref+" FROM "+schema.QuoteIdent(t.Name)+
		" AS t WHERE "+ref+" <> '' LIMIT "+strconv.Itoa(limit))
	if err != nil {
		return nil, s.inspectError(err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, s.clean(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, s.inspectError(err)
	}
	return out, nil
}

// Highest returns the highest values of a table's integer key, in falling order.
// It walks the index of the key and stops at the limit, so the size of the table
// does not matter.
func (s *Snapshot) Highest(ctx context.Context, t *schema.Table, limit int, timeout time.Duration) (out []string, err error) {
	ref := columnRef(t.Columns[t.Key[0]])
	rows, err := s.conn.QueryContext(ctx, "SELECT "+timeHint(timeout)+" "+ref+" FROM "+schema.QuoteIdent(t.Name)+
		" AS t ORDER BY "+ref+" DESC LIMIT "+strconv.Itoa(limit))
	if err != nil {
		return nil, s.inspectError(err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, s.clean(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, s.inspectError(err)
	}
	return out, nil
}

// Reference describes a possible relation to test with Sample.
type Reference struct {
	Child, Parent         *schema.Table
	ChildCols, ParentCols []int
	TypeCol               int      // Only used with TypeValues.
	TypeValues            []string // Limits the child rows to these types.
}

const sampleSize = 200

// Sample takes some different values of the child columns and counts how many of
// them exist in the parent. No value leaves the server.
func (s *Snapshot) Sample(ctx context.Context, r Reference, timeout time.Duration) (found, checked int, err error) {
	var picked, where, match []string
	for i, c := range r.ChildCols {
		ref := columnRef(r.Child.Columns[c])
		alias := "v" + strconv.Itoa(i)
		picked = append(picked, ref+" AS "+alias)
		where = append(where, ref+" IS NOT NULL")
		match = append(match, "p."+schema.QuoteIdent(r.Parent.Columns[r.ParentCols[i]].Name)+" = s."+alias)
	}
	var args []any
	if len(r.TypeValues) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(r.TypeValues)), ", ")
		where = append(where, columnRef(r.Child.Columns[r.TypeCol])+" IN ("+marks+")")
		for _, v := range r.TypeValues {
			args = append(args, v)
		}
	}
	text := fmt.Sprintf("SELECT %s COALESCE(SUM(EXISTS(SELECT 1 FROM %s AS p WHERE %s)), 0), COUNT(*) FROM "+
		"(SELECT DISTINCT %s FROM %s AS t WHERE %s LIMIT %d) AS s",
		timeHint(timeout), schema.QuoteIdent(r.Parent.Name), strings.Join(match, " AND "),
		strings.Join(picked, ", "), schema.QuoteIdent(r.Child.Name), strings.Join(where, " AND "), sampleSize)
	if err := s.conn.QueryRowContext(ctx, text, args...).Scan(&found, &checked); err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1267 {
			return 0, 0, nil // The collations do not compare, so there is no evidence.
		}
		return 0, 0, s.inspectError(err)
	}
	return found, checked, nil
}

func timeHint(timeout time.Duration) string {
	return fmt.Sprintf("/*+ MAX_EXECUTION_TIME(%d) */", max(1, timeout.Milliseconds()))
}

func (s *Snapshot) inspectError(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == 3024 {
		return ErrTooSlow
	}
	return s.clean(err)
}
