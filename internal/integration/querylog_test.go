package integration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	mysqlsource "github.com/itsumeshp/rowpull/internal/source"
)

// recordStatements runs fn while the test server writes its general log to a
// table. It returns what the server logged for connections that the reader user
// opened to the given database meanwhile. Other connections are left out, such
// as those of this test itself. The log settings are always put back.
func recordStatements(t *testing.T, database string, fn func()) []string {
	t.Helper()
	root := admin(t)
	var enabled, output string
	if err := root.QueryRow("SELECT @@GLOBAL.general_log, @@GLOBAL.log_output").Scan(&enabled, &output); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if _, err := root.Exec("SET GLOBAL general_log = " + enabled + ", GLOBAL log_output = '" + output + "'"); err != nil {
			t.Errorf("restore the log settings: %v", err)
		}
		if _, err := root.Exec("TRUNCATE TABLE mysql.general_log"); err != nil {
			t.Errorf("empty the log: %v", err)
		}
	}
	defer restore()
	mustExec(t, root, "SET GLOBAL general_log = OFF; TRUNCATE TABLE mysql.general_log; SET GLOBAL log_output = 'TABLE', GLOBAL general_log = ON")
	fn()
	mustExec(t, root, "SET GLOBAL general_log = OFF")

	statements := strs(t, root, fmt.Sprintf(`SELECT CONCAT(command_type, ': ', CONVERT(argument USING utf8mb4)) FROM mysql.general_log
		WHERE command_type IN ('Prepare', 'Execute', 'Query') AND thread_id IN (
			SELECT thread_id FROM mysql.general_log WHERE command_type = 'Connect' AND argument LIKE 'reader@%% on %s using %%')
		ORDER BY event_time`, strings.ReplaceAll(database, "_", `\\_`)))
	restore()
	if !slices.ContainsFunc(statements, func(s string) bool { return strings.HasPrefix(s, "Execute: ") }) {
		t.Fatal("the log has no executed prepared statement, so it proves nothing")
	}
	return statements
}

// sent returns the statements that hold the value in any form.
func sent(statements []string, value string) []string {
	var out []string
	for _, s := range statements {
		if slices.ContainsFunc(forms(value), func(form string) bool { return strings.Contains(s, form) }) {
			out = append(out, s)
		}
	}
	return out
}

func readOnly(t *testing.T, database string, fn func(context.Context, *mysqlsource.Snapshot, *schema.Schema)) {
	t.Helper()
	ctx := context.Background()
	snap, err := mysqlsource.Open(ctx, readerDSN(database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	s, err := snap.Schema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fn(ctx, snap, s)
}

// Masking must not send original values back to the source, where they could
// end up in a query log that many people can read.
func TestMaskedOriginalsAreNotSentToTheSource(t *testing.T) {
	needMySQL(t)
	rel, pol := relationsFile(t), examplePolicy(t)
	p, err := policy.Parse(fixture.Policy)
	if err != nil {
		t.Fatal(err)
	}
	type original struct {
		table, column string
		values        []string
	}
	var originals []original
	name, db := load(t, pull(t, source, "orders:48213", "--relations", rel).stdout)
	for table, columns := range loadSchema(t, db, name).Tables {
		for _, c := range columns.Columns {
			if d, ok := p.Decision(table, c.Name); !ok || !d.Masks() {
				continue
			}
			o := original{table: table, column: c.Name}
			for _, v := range strs(t, db, "SELECT "+schema.QuoteIdent(c.Name)+" FROM "+schema.QuoteIdent(table)) {
				if len(v) >= 4 && !strings.HasPrefix(v, "0000-00-00") {
					o.values = append(o.values, v)
				}
			}
			originals = append(originals, o)
		}
	}

	export := recordStatements(t, source, func() {
		maskedPull(t, source, nil, "orders:48213", "--relations", rel, "--policy", pol)
		maskedPull(t, source, nil, "orders:48213", "--relations", rel, "--policy", pol, "--dry-run")
	})
	// The control sends every original on purpose, with the same code that
	// checks masked rows. The search must find each of them.
	control := recordStatements(t, source, func() {
		readOnly(t, source, func(ctx context.Context, snap *mysqlsource.Snapshot, s *schema.Schema) {
			for _, o := range originals {
				table := s.Tables[o.table]
				col, _ := table.ColumnIndex(o.column)
				for _, v := range o.values {
					_, err := snap.Eval(ctx, table, []int{col}, [][]schema.Value{{schema.Text(v)}}, []string{schema.QuoteIdent(o.column) + " IS NULL"})
					if err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	})
	searched := 0
	for _, o := range originals {
		searched += len(o.values)
		for _, v := range o.values {
			if found := sent(export, v); len(found) > 0 {
				t.Errorf("an original of %s.%s was sent to the source in %d statement(s), first: %.300s", o.table, o.column, len(found), found[0])
				break // One report per column is enough.
			}
			if len(sent(control, v)) == 0 {
				t.Errorf("%s.%s: the search misses a value that was really sent", o.table, o.column)
			}
		}
	}
	if searched < 40 {
		t.Errorf("only %d values were searched for", searched)
	}
}

// Where a masked column is itself a key, traversal has to look rows up by it.
// Nothing but these lookups may send it. Kept columns are sent only when one
// expression mixes them with a masked column.
func TestOnlyLookupsSendMaskedKeys(t *testing.T) {
	needMySQL(t)
	const ddl = `
		CREATE TABLE people (mail VARCHAR(80) PRIMARY KEY, nick VARCHAR(40), kept VARCHAR(40), size FLOAT, note VARCHAR(40),
			low VARCHAR(80) AS (LOWER(nick)), UNIQUE KEY pair (nick, kept, size), UNIQUE KEY lows (low, kept),
			UNIQUE KEY fx ((UPPER(kept)), nick), CHECK (nick <> note));
		CREATE TABLE logins (id INT PRIMARY KEY, mail VARCHAR(80), FOREIGN KEY (mail) REFERENCES people (mail));`
	const pol = `{"version": 1, "tables": {
		"people": {"mail": "email", "nick": "hash", "kept": "keep", "size": "keep", "note": "keep"},
		"logins": {"id": "keep", "mail": "email"}}}`
	src, db := newDatabase(t, ddl)
	mustExec(t, db, `INSERT INTO people (mail, nick, kept, size, note) VALUES ('ann@corp.test', 'NickOriginal', 'KeptOriginal', 1.5, 'NoteOriginal');
		INSERT INTO logins VALUES (1, 'ANN@corp.test')`)
	path := writeFile(t, "p.json", []byte(pol))
	statements := recordStatements(t, src, func() { maskedPull(t, src, nil, "logins:1", "--policy", path) })

	for _, v := range []string{"NickOriginal", "KeptOriginal"} {
		if found := sent(statements, v); len(found) > 0 {
			t.Errorf("%s was sent: %.300s", v, found[0])
		}
	}
	lookups := sent(statements, "ANN@corp.test")
	if len(lookups) == 0 {
		t.Error("the parent lookup must send the key, is the log complete?")
	}
	for _, s := range lookups {
		if !strings.Contains(s, "FROM `people` AS t WHERE t.`mail` = ") {
			t.Errorf("a masked key was sent outside a row lookup: %.300s", s)
		}
	}
	// The CHECK needs nick and note together, so note is sent. This is documented.
	if len(sent(statements, "NoteOriginal")) == 0 {
		t.Error("note is no longer sent, update the documentation in --help")
	}
}
