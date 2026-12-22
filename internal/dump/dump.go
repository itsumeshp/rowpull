// Package dump writes a slice as a SQL file.
package dump

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// An INSERT is closed when it reaches either limit. One row larger than
// maxStatementBytes gets a statement of its own.
const (
	maxStatementRows  = 200
	maxStatementBytes = 1 << 20
)

// The mode is strict so that a value that does not fit stops the load instead
// of being changed silently. Zero and invalid dates are allowed because the
// source may hold them.
const header = `-- Load this into an empty copy of the schema.
SET @rowpull_client = @@SESSION.character_set_client,
  @rowpull_results = @@SESSION.character_set_results,
  @rowpull_collation = @@SESSION.collation_connection,
  @rowpull_fk = @@SESSION.foreign_key_checks,
  @rowpull_mode = @@SESSION.sql_mode,
  @rowpull_tz = @@SESSION.time_zone;
SET NAMES utf8mb4;
SET SESSION foreign_key_checks = 0,
  SESSION sql_mode = 'STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO,ALLOW_INVALID_DATES',
  SESSION time_zone = '+00:00';
START TRANSACTION;
`

const (
	unmaskedNotice = "-- Slice written by rowpull. WARNING: the data is not masked.\n"
	maskedNotice   = "-- Slice written by rowpull. The data is pseudonymised, not anonymous. Columns that\n" +
		"-- the policy keeps hold the original values and can still identify people.\n"
)

const footer = `
COMMIT;
SET SESSION foreign_key_checks = @rowpull_fk,
  SESSION sql_mode = @rowpull_mode,
  SESSION time_zone = @rowpull_tz,
  SESSION character_set_client = @rowpull_client,
  SESSION character_set_results = @rowpull_results,
  SESSION collation_connection = @rowpull_collation;
`

// Write writes the whole slice. The same slice always gives the same bytes.
func Write(w io.Writer, res *slice.Result) error {
	// bufio keeps the first write error and returns it from Flush.
	out := bufio.NewWriterSize(w, 1<<16)
	notice := unmaskedNotice
	if res.Masked {
		notice = maskedNotice
	}
	_, _ = out.WriteString(notice + header)
	for _, t := range res.Tables {
		if err := writeTable(out, t); err != nil {
			return err
		}
	}
	_, _ = out.WriteString(footer)
	return out.Flush()
}

func writeTable(out *bufio.Writer, t slice.TableRows) error {
	var cols []int
	var names []string
	for i, c := range t.Table.Columns {
		if !c.Generated {
			cols = append(cols, i)
			names = append(names, schema.QuoteIdent(c.Name))
		}
	}
	insert := "INSERT INTO " + schema.QuoteIdent(t.Table.Name) + " (" + strings.Join(names, ", ") + ") VALUES\n"
	_, _ = out.WriteString("\n")
	rows, size := 0, 0
	for _, row := range t.Rows {
		values := make([]string, len(cols))
		for i, c := range cols {
			lit, err := Literal(t.Table.Columns[c].Kind, row[c])
			if err != nil {
				return fmt.Errorf("write %s.%s: %w", t.Table.Name, t.Table.Columns[c].Name, err)
			}
			values[i] = lit
		}
		tuple := "(" + strings.Join(values, ", ") + ")"
		if rows > 0 && (rows == maxStatementRows || size+len(tuple) > maxStatementBytes) {
			_, _ = out.WriteString(";\n")
			rows, size = 0, 0
		}
		if rows == 0 {
			_, _ = out.WriteString(insert)
		} else {
			_, _ = out.WriteString(",\n")
		}
		_, _ = out.WriteString(tuple)
		rows++
		size += len(tuple)
	}
	if rows > 0 {
		_, _ = out.WriteString(";\n")
	}
	return nil
}

// Literal returns the SQL literal that stores exactly v. Errors do not contain
// the value.
func Literal(kind schema.Kind, v schema.Value) (string, error) {
	if !v.Valid {
		return "NULL", nil
	}
	switch kind {
	case schema.KindInt, schema.KindDecimal, schema.KindBit:
		if !isNumber(v.Data) {
			return "", fmt.Errorf("the source returned something that is not a number")
		}
		return v.Data, nil
	case schema.KindFloat:
		f, err := strconv.ParseFloat(v.Data, 64)
		if err != nil {
			return "", fmt.Errorf("the source returned something that is not a number")
		}
		// The exponent makes MySQL read it as a double, not as a decimal.
		return strconv.FormatFloat(f, 'e', -1, 64), nil
	case schema.KindBinary, schema.KindGeometry:
		return "x'" + hex.EncodeToString([]byte(v.Data)) + "'", nil
	case schema.KindString, schema.KindTemporal, schema.KindJSON:
		return "'" + escaper.Replace(v.Data) + "'", nil
	default:
		return "", fmt.Errorf("the column type is not supported")
	}
}

var escaper = strings.NewReplacer(
	`\`, `\\`, `'`, `\'`, "\x00", `\0`, "\n", `\n`, "\r", `\r`, "\x1a", `\Z`,
)

func isNumber(s string) bool {
	s = strings.TrimPrefix(s, "-")
	digits, dots := 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '.':
			dots++
		default:
			return false
		}
	}
	return digits > 0 && dots <= 1
}
