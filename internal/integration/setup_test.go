// Package integration tests rowpull against the MySQL from docker-compose.yml.
package integration

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/schema"
)

// The address is fixed on purpose, so the tests can never reach another MySQL.
const address = "127.0.0.1:33306"

const skipMessage = "SKIPPED: no MySQL at " + address + ", start it with: docker compose up -d --wait"

var (
	available bool
	prefix    = fmt.Sprintf("rowpull_test_%d_", os.Getpid())
	source    = prefix + "src"
	counter   atomic.Int64
)

func dsn(user, password, database string) string {
	return fmt.Sprintf("%s:%s@tcp(%s)/%s", user, password, address, database)
}

func readerDSN(database string) string { return dsn("reader", "reader_throwaway", database) }

// open connects as root on a single connection, so session settings persist.
func open(database string) (*sql.DB, error) {
	db, err := sql.Open("mysql", dsn("root", "rowpull_throwaway", database)+"?multiStatements=true&timeout=2s")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// binaryDir holds the binary that the terminal tests build, if they ran.
var binaryDir string

func TestMain(m *testing.M) {
	code := runAll(m)
	if binaryDir != "" {
		_ = os.RemoveAll(binaryDir)
	}
	os.Exit(code)
}

func runAll(m *testing.M) int {
	_ = mysql.SetLogger(&mysql.NopLogger{})
	admin, err := open("")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = admin.Close() }()
	if err := admin.Ping(); err != nil {
		if os.Getenv("ROWPULL_REQUIRE_MYSQL") != "" {
			fmt.Fprintf(os.Stderr, "MySQL is required but not available at %s: %v\n", address, err)
			return 1
		}
		fmt.Fprintln(os.Stderr, skipMessage)
		return m.Run() // Every test skips with the same message.
	}
	available = true
	defer func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + source) }()
	if err := createSource(admin); err != nil {
		fmt.Fprintf(os.Stderr, "create fixture: %v\n", err)
		return 1
	}
	return m.Run()
}

func createSource(admin *sql.DB) error {
	if _, err := admin.Exec(fixture.Reader + "CREATE DATABASE " + source); err != nil {
		return err
	}
	db, err := open(source)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(fixture.Schema); err != nil {
		return err
	}
	_, err = db.Exec(fixture.Data)
	return err
}

func needMySQL(t *testing.T) {
	t.Helper()
	if !available {
		t.Skip(skipMessage)
	}
}

// newDatabase creates a database that is dropped after the test.
func newDatabase(t *testing.T, ddl string) (string, *sql.DB) {
	t.Helper()
	name := fmt.Sprintf("%sdb%d", prefix, counter.Add(1))
	admin, err := open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := admin.Exec("DROP DATABASE " + name)
		if err != nil {
			t.Error(err)
		}
		_ = admin.Close()
	})
	mustExec(t, admin, "CREATE DATABASE "+name)
	db, err := open(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, ddl)
	return name, db
}

func mustExec(t *testing.T, db *sql.DB, text string) {
	t.Helper()
	if _, err := db.Exec(text); err != nil {
		t.Fatal(err)
	}
}

func number(t *testing.T, db *sql.DB, text string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(text).Scan(&n); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return n
}

type output struct {
	code           int
	stdout, stderr string
}

// rowpull runs an export as the SELECT-only user. Tests that are not about
// masking name no policy and get the original data.
func rowpull(t *testing.T, database string, args ...string) output {
	t.Helper()
	if !slices.Contains(args, "--policy") && !slices.Contains(args, "--dry-run") {
		args = append([]string{"--unsafe-no-mask"}, args...)
	}
	return command(t, database, nil, args...)
}

// command runs exactly the given arguments, with extra environment variables.
func command(t *testing.T, database string, extra map[string]string, args ...string) output {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if args[0] != "policy" && args[0] != "relations" {
		args = append([]string{"--verbose"}, args...) // Many tests are about the details.
	}
	var stdout, stderr bytes.Buffer
	env := func(name string) string {
		if name == "ROWPULL_DSN" {
			return readerDSN(database)
		}
		return extra[name]
	}
	code := cli.Run(ctx, args, env, &stdout, &stderr)
	if strings.Contains(stderr.String(), "reader_throwaway") {
		t.Errorf("stderr shows the password: %s", stderr.String())
	}
	return output{code, stdout.String(), stderr.String()}
}

func pull(t *testing.T, database string, args ...string) output {
	t.Helper()
	out := rowpull(t, database, args...)
	if out.code != cli.ExitOK {
		t.Fatalf("exit code %d: %s", out.code, out.stderr)
	}
	return out
}

func relationsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "relations.json")
	if err := os.WriteFile(path, fixture.Relations, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// load runs the slice in an empty copy of the fixture schema.
func load(t *testing.T, script string) (string, *sql.DB) {
	t.Helper()
	name, db := newDatabase(t, fixture.Schema)
	mustExec(t, db, script)
	return name, db
}

// counts returns the row count of each table that is not empty.
func counts(t *testing.T, db *sql.DB, name string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for table := range loadSchema(t, db, name).Tables {
		if n := number(t, db, "SELECT COUNT(*) FROM "+schema.QuoteIdent(table)); n > 0 {
			out[table] = n
		}
	}
	return out
}

func loadSchema(t *testing.T, db *sql.DB, name string) *schema.Schema {
	t.Helper()
	s, err := schema.Load(context.Background(), db, name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// assertNoOrphans checks every foreign key that MySQL reports, plus the given
// virtual ones, with plain queries. It does not use rowpull's own relations.
func assertNoOrphans(t *testing.T, db *sql.DB, virtual ...string) {
	t.Helper()
	rows, err := db.Query(`SELECT TABLE_NAME, REFERENCED_TABLE_NAME,
			GROUP_CONCAT(CONCAT('c.', COLUMN_NAME, ' = p.', REFERENCED_COLUMN_NAME) SEPARATOR ' AND '),
			GROUP_CONCAT(CONCAT('c.', COLUMN_NAME, ' IS NOT NULL') SEPARATOR ' AND ')
		FROM information_schema.KEY_COLUMN_USAGE
		WHERE TABLE_SCHEMA = DATABASE() AND REFERENCED_TABLE_NAME IS NOT NULL
		GROUP BY TABLE_NAME, CONSTRAINT_NAME, REFERENCED_TABLE_NAME`)
	if err != nil {
		t.Fatal(err)
	}
	checks := slices.Clone(virtual)
	for rows.Next() {
		var child, parent, on, set string
		if err := rows.Scan(&child, &parent, &on, &set); err != nil {
			t.Fatal(err)
		}
		checks = append(checks, orphanQuery(child, parent, on, set))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(checks) == len(virtual) {
		t.Fatal("found no foreign keys to check")
	}
	for _, q := range checks {
		if n := number(t, db, q); n != 0 {
			t.Errorf("%d orphan(s): %s", n, q)
		}
	}
}

func orphanQuery(child, parent, on, where string) string {
	return fmt.Sprintf("SELECT COUNT(*) FROM %s c WHERE %s AND NOT EXISTS (SELECT 1 FROM %s p WHERE %s)", child, where, parent, on)
}

var virtualChecks = []string{
	orphanQuery("audit_logs", "orders", "p.id = c.order_ref", "c.order_ref IS NOT NULL"),
	orphanQuery("audit_logs", "users", "p.id = c.actor_id", "c.actor_id IS NOT NULL"),
	orphanQuery("comments", "orders", "p.id = c.commentable_id", `c.commentable_type = 'App\\Models\\Order'`),
	orphanQuery("comments", "products", "p.id = c.commentable_id", `c.commentable_type = 'App\\Models\\Product'`),
	orphanQuery("comments", "comments", "p.id = c.commentable_id", `c.commentable_type = 'App\\Models\\Comment'`),
}

// assertSameRows checks that every loaded row is also in the source, byte for
// byte and with at most as many copies.
func assertSameRows(t *testing.T, db *sql.DB, sourceName, targetName string) {
	t.Helper()
	mustExec(t, db, "SET SESSION time_zone = '+00:00'")
	for name, table := range loadSchema(t, db, targetName).Tables {
		exprs := make([]string, len(table.Columns))
		for i, c := range table.Columns {
			col := schema.QuoteIdent(c.Name)
			switch c.Kind {
			case schema.KindFloat:
				col = "CAST(" + col + " * 1e0 AS CHAR)"
			case schema.KindJSON:
				col = "CONCAT(JSON_TYPE(" + col + "), CAST(" + col + " AS CHAR))"
			case schema.KindBit:
				col = "CAST(" + col + " AS UNSIGNED)"
			default:
				col = "CAST(" + col + " AS BINARY)"
			}
			exprs[i] = "COALESCE(HEX(" + col + "), 'NULL')"
		}
		read := func(database string) map[string]int {
			q := fmt.Sprintf("SELECT CONCAT_WS('|', %s) FROM %s.%s", strings.Join(exprs, ", "), database, schema.QuoteIdent(name))
			rows, err := db.Query(q)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out := map[string]int{}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				out[line]++
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return out
		}
		original := read(sourceName)
		for line, n := range read(targetName) {
			if n > original[line] {
				t.Errorf("%s: a loaded row appears %d time(s), but %d in the source:\n%.600s", name, n, original[line], line)
			}
		}
	}
}

func admin(t *testing.T) *sql.DB {
	t.Helper()
	db, err := open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
