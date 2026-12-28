package integration

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	mysqlsource "github.com/itsumeshp/rowpull/internal/source"
)

// mainSlice is worked out by hand from fixture/data.sql.
var mainSlice = map[string]int{
	"orders": 1, "order_items": 3, "products": 3, "product_variants": 2, "categories": 4,
	"coupons": 1, "users": 5, "addresses": 3, "payments": 2, "refunds": 1, "shipments": 1,
	"shipment_items": 2, "comments": 3, "order_events": 4, "audit_logs": 2, "type_samples": 3,
}

func TestMainSeed(t *testing.T) {
	needMySQL(t)
	out := pull(t, source, "orders:48213", "--relations", relationsFile(t))
	name, db := load(t, out.stdout)
	if got := counts(t, db, name); !maps.Equal(got, mainSlice) {
		t.Errorf("row counts\ngot  %v\nwant %v", got, mainSlice)
	}
	assertNoOrphans(t, db, virtualChecks...)
	assertSameRows(t, db, source, name)
	if !strings.Contains(out.stderr, "UNMASKED") {
		t.Error("the unmasked data warning is missing")
	}
	if again := pull(t, source, "orders:48213", "--relations", relationsFile(t)); again.stdout != out.stdout {
		t.Error("two runs gave different files")
	}
}

// The orphan and row checks above must be able to fail.
func TestChecksDetectDamage(t *testing.T) {
	needMySQL(t)
	_, db := load(t, pull(t, source, "orders:48213").stdout)
	mustExec(t, db, "SET foreign_key_checks = 0; DELETE FROM product_variants WHERE variant_code = 'RED'")
	q := orphanQuery("order_items", "product_variants",
		"p.product_id = c.product_id AND p.variant_code = c.variant_code", "c.variant_code IS NOT NULL")
	if number(t, db, q) != 1 {
		t.Error("the orphan query did not find a removed composite parent")
	}
}

// Order to user must not continue to the other 301 orders of that user, and
// order to product must not continue to the 2500 other order lines.
func TestNoExplosion(t *testing.T) {
	needMySQL(t)
	if n := number(t, admin(t), "SELECT COUNT(*) FROM "+source+".orders WHERE user_id = 501"); n != 302 {
		t.Fatalf("the fixture has %d orders for user 501, want 302", n)
	}
	out := pull(t, source, "orders:48213", "--relations", relationsFile(t), "--depth", "10", "--max-children", "100000")
	name, db := load(t, out.stdout)
	if got := counts(t, db, name); !maps.Equal(got, mainSlice) {
		t.Errorf("a deeper limit changed the slice\ngot  %v\nwant %v", got, mainSlice)
	}
}

// Address 701 is a parent of user 501 (default address) and also its child.
// Order 48300 of another user hangs below that address only.
func TestRowReachedAsParentAndChild(t *testing.T) {
	needMySQL(t)
	out := pull(t, source, "users:501", "--relations", relationsFile(t))
	name, db := load(t, out.stdout)
	if number(t, db, "SELECT COUNT(*) FROM orders WHERE id = 48300") != 1 {
		t.Error("the children of address 701 were not followed")
	}
	if !strings.Contains(out.stderr, "TRUNCATED orders(user_id) -> users(id): 1 parent row(s) have more than 100 children") {
		t.Errorf("no truncation report: %s", out.stderr)
	}
	if n := number(t, db, "SELECT COUNT(*) FROM orders WHERE user_id = 501"); n != 100 {
		t.Errorf("got %d orders for user 501, want the limit of 100", n)
	}
	// Audit row 5 names an order that the source does not have either. That must
	// be the only orphan, and it must be reported.
	assertNoOrphans(t, db, virtualChecks[1:]...)
	if number(t, db, virtualChecks[0]) != 1 || number(t, db, virtualChecks[0]+" AND c.id <> 5") != 0 {
		t.Error("audit row 5 must be the only audit row without its order")
	}
	if !strings.Contains(out.stderr, "1 reference(s) in audit_logs(order_ref) -> orders(id) point to rows that do not exist") {
		t.Errorf("the broken source reference is not reported: %s", out.stderr)
	}
	assertSameRows(t, db, source, name)
}

func TestRelationOrderDoesNotMatter(t *testing.T) {
	needMySQL(t)
	ctx := context.Background()
	snap, err := mysqlsource.Open(ctx, readerDSN(source))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	var first map[string][]schema.Row
	for turn := range 5 {
		s, err := snap.Schema(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := len(s.Relations)
		rotated := append([]*schema.Relation{}, s.Relations[turn*n/5:]...)
		s.Relations = append(rotated, s.Relations[:turn*n/5]...)
		res, err := slice.Collect(ctx, s, snap, s.Tables["users"], []schema.Value{schema.Text("501")}, slice.Options{Depth: 2, MaxChildren: 7})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]schema.Row{}
		for _, tr := range res.Tables {
			got[tr.Table.Name] = tr.Rows
		}
		if first == nil {
			first = got
		} else if fmt.Sprint(first) != fmt.Sprint(got) {
			t.Fatalf("turn %d gave another slice", turn)
		}
	}
}

func TestOtherSeeds(t *testing.T) {
	needMySQL(t)
	tests := []struct {
		name string
		args []string
		want map[string]int
	}{
		{"category cycle", []string{"products:390", "--depth", "0"}, map[string]int{"products": 1, "categories": 2}},
		{"self reference", []string{"categories:92", "--depth", "5"},
			map[string]int{"categories": 1, "products": 1, "order_items": 1, "orders": 1, "users": 1}},
		{"composite key", []string{"order_items:line_no=1,order_id=48213", "--depth", "1"},
			map[string]int{"order_items": 1, "shipment_items": 1, "shipments": 1, "orders": 1, "users": 1,
				"addresses": 2, "coupons": 1, "products": 1, "product_variants": 1, "categories": 3}},
		{"text key by collation", []string{"coupons:welcome10", "--depth", "0"}, map[string]int{"coupons": 1}},
		{"parents only", []string{"payments:900", "--depth", "0"},
			map[string]int{"payments": 1, "orders": 1, "users": 1, "addresses": 2, "coupons": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, db := load(t, pull(t, source, tt.args...).stdout)
			got := counts(t, db, name)
			if !maps.Equal(got, tt.want) {
				t.Errorf("got  %v\nwant %v", got, tt.want)
			}
			assertNoOrphans(t, db)
			assertSameRows(t, db, source, name)
		})
	}
}

// Every awkward value survives, and the settings of the loading session (here
// chosen to be hostile) come back afterwards.
func TestTypesRoundTripAndSettingsAreRestored(t *testing.T) {
	needMySQL(t)
	const settings = `SELECT CONCAT_WS('|', @@foreign_key_checks, @@sql_mode, @@time_zone,
		@@character_set_client, @@character_set_results, @@collation_connection)`
	for _, id := range []string{"1", "2", "3", "18446744073709551615", "18446744073709551614"} {
		out := pull(t, source, "type_samples:"+id)
		name, db := newDatabase(t, fixture.Schema)
		mustExec(t, db, "SET NAMES latin1; SET time_zone = '+05:30', sql_mode = 'ANSI_QUOTES,NO_BACKSLASH_ESCAPES', foreign_key_checks = 1")
		var before, after string
		if err := db.QueryRow(settings).Scan(&before); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, out.stdout)
		if err := db.QueryRow(settings).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if before != after {
			t.Errorf("settings changed from %s to %s", before, after)
		}
		mustExec(t, db, "SET NAMES utf8mb4; SET sql_mode = ''")
		if n := number(t, db, "SELECT COUNT(*) FROM type_samples WHERE id = "+id); n != 1 {
			t.Errorf("row %s was not loaded", id)
		}
		assertSameRows(t, db, source, name)
	}
}

// The file is meant for the mysql client, which has its own parser.
func TestLoadWithMySQLClient(t *testing.T) {
	needMySQL(t)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("SKIPPED: docker is not installed")
	}
	path := filepath.Join(t.TempDir(), "slice.sql")
	out := pull(t, source, "orders:48213", "--relations", relationsFile(t), "--out", path)
	if out.stdout != "" {
		t.Error("--out must keep stdout empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("file mode is %v, want 0600", info.Mode().Perm())
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	name, db := newDatabase(t, fixture.Schema)
	cmd := exec.Command(docker, "exec", "-i", "-e", "MYSQL_PWD=rowpull_throwaway", "rowpull-mysql", "mysql", "-uroot", name)
	cmd.Stdin = file
	if text, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if got := counts(t, db, name); !maps.Equal(got, mainSlice) {
		t.Errorf("got  %v\nwant %v", got, mainSlice)
	}
	assertNoOrphans(t, db, virtualChecks...)
	assertSameRows(t, db, source, name)
}

func TestWarnings(t *testing.T) {
	needMySQL(t)
	rel := relationsFile(t)
	out := pull(t, source, "comments:1006", "--relations", rel)
	if !strings.Contains(out.stderr, `type 'App\Models\Invoice' in comments.commentable_type is not in the relations file`) {
		t.Errorf("no warning for an unmapped type: %s", out.stderr)
	}
	out = pull(t, source, "audit_logs:5", "--relations", rel)
	if !strings.Contains(out.stderr, "1 reference(s) in audit_logs(order_ref) -> orders(id) point to rows that do not exist") {
		t.Errorf("no warning for a dangling virtual reference: %s", out.stderr)
	}
	if strings.Contains(out.stderr, "99999999") {
		t.Error("the warning shows a row value")
	}
}

func TestDryRun(t *testing.T) {
	needMySQL(t)
	out := pull(t, source, "--dry-run", "orders:48213", "--relations", relationsFile(t))
	for _, want := range []string{"seed row", "child via order_items(order_id) -> orders(id)", "parent via orders(user_id) -> users(id)"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, out.stdout)
		}
	}
	if strings.Contains(out.stdout, "INSERT") || strings.Contains(out.stdout, "example.test") || strings.Contains(out.stdout, "48213") {
		t.Errorf("a dry run must not show data:\n%s", out.stdout)
	}
}

func TestFailures(t *testing.T) {
	needMySQL(t)
	wrongPassword := dsn("reader", "hunter2", source)
	unknownDatabase := readerDSN(prefix + "nope")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing row", []string{"orders:987654"}, "no row in orders has the given key (id)"},
		{"impossible key", []string{"orders:-1"}, "no row in orders"},
		{"unknown table", []string{"nope:1"}, `unknown table "nope"`},
		{"not a number", []string{"orders:987654x"}, "orders.id must be a whole number"},
		{"composite key as a single value", []string{"order_items:987654"}, "use order_items:order_id=...,line_no=..."},
		{"seed without a key", []string{"order_events:1"}, "no primary key"},
		{"wrong password", []string{"orders:1", "--dsn", wrongPassword}, "Access denied"},
		{"unknown database", []string{"orders:1", "--dsn", unknownDatabase}, "cannot connect"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.sql")
			out := rowpull(t, source, append(tt.args, "--out", path)...)
			if out.code != cli.ExitFailure || !strings.Contains(out.stderr, tt.want) {
				t.Errorf("code %d, stderr %q", out.code, out.stderr)
			}
			if strings.Contains(out.stderr, "987654") || strings.Contains(out.stderr, "hunter2") {
				t.Errorf("stderr shows a value or password: %s", out.stderr)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Error("a failed run left a file")
			}
		})
	}
}

// Keys of every type that needs special binding, each with a close neighbour
// that a sloppy comparison would confuse with the right row.
func TestKeyTypes(t *testing.T) {
	needMySQL(t)
	tests := []struct{ name, typ, value, neighbour string }{
		{"unsigned bigint", "BIGINT UNSIGNED", "9007199254740993", "9007199254740992"},
		{"largest bigint", "BIGINT UNSIGNED", "18446744073709551615", "18446744073709551614"},
		{"decimal", "DECIMAL(30,5)", "1234567890123456789.12345", "1234567890123456789.12346"},
		{"binary", "BINARY(4)", "x'00FF2700'", "x'00FF2701'"},
		{"varbinary", "VARBINARY(20)", "x'C328'", "x'C329'"},
		{"text", "VARCHAR(50) COLLATE utf8mb4_bin", `'it''s, "é" \\'`, "'its'"},
		{"latin1", "VARCHAR(50) CHARACTER SET latin1 COLLATE latin1_bin", "'é'", "'è'"},
		{"date and time", "DATETIME(6)", "'2024-01-01 00:00:00.000001'", "'2024-01-01 00:00:00.000002'"},
		{"timestamp", "TIMESTAMP(6)", "'2024-01-01 00:00:00.000001'", "'2024-01-01 00:00:00.000002'"},
		{"bit", "BIT(64)", "b'1000000000000000000000000000000000000000000000000000000000000001'", "b'1'"},
		{"year", "YEAR", "2024", "2025"},
		{"double", "DOUBLE", "0.30000000000000004", "0.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ddl := fmt.Sprintf(`CREATE TABLE p (k %[1]s NOT NULL PRIMARY KEY);
				CREATE TABLE c (id INT PRIMARY KEY, k %[1]s NOT NULL, FOREIGN KEY (k) REFERENCES p (k));`, tt.typ)
			src, db := newDatabase(t, ddl)
			mustExec(t, db, fmt.Sprintf("INSERT INTO p VALUES (%[1]s), (%[2]s); INSERT INTO c VALUES (1, %[1]s), (2, %[2]s), (3, %[1]s)", tt.value, tt.neighbour))
			for seed, rows := range map[string]int{"c:1": 2, "c:2": 2} {
				name, target := newDatabase(t, ddl)
				mustExec(t, target, pull(t, src, seed).stdout)
				if got := counts(t, target, name); got["p"] != 1 || got["c"] != rows-1 {
					t.Errorf("%s: got %v", seed, got)
				}
				assertNoOrphans(t, target)
				assertSameRows(t, target, src, name)
			}

			// The same key in the other direction, from parent to children.
			ctx := context.Background()
			snap, err := mysqlsource.Open(ctx, readerDSN(src))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = snap.Close() }()
			s, err := snap.Schema(ctx)
			if err != nil {
				t.Fatal(err)
			}
			child := s.Tables["c"]
			found, err := snap.Fetch(ctx, slice.Query{Table: child, Cols: []int{0}, Keys: [][]schema.Value{{schema.Text("1")}}})
			if err != nil {
				t.Fatal(err)
			}
			res, err := slice.Collect(ctx, s, snap, s.Tables["p"], []schema.Value{found[0][0][1]}, slice.Options{Depth: 1, MaxChildren: 10})
			if err != nil {
				t.Fatal(err)
			}
			if res.Total() != 3 {
				t.Errorf("parent with its two children: got %d rows, want 3", res.Total())
			}
		})
	}
}

// Out-of-range key values (such as 1.0000 for DECIMAL(4,4), or NaN for DOUBLE)
// must never clamp or error into matching another row.
func TestOutOfRangeKeysDoNotClamp(t *testing.T) {
	needMySQL(t)
	src, _ := newDatabase(t, `
		CREATE TABLE decs (k DECIMAL(4,4) NOT NULL PRIMARY KEY);
		CREATE TABLE flts (k DOUBLE NOT NULL PRIMARY KEY);
		INSERT INTO decs VALUES (0.9999);
		INSERT INTO flts VALUES (1);`)

	for _, tt := range []struct {
		seed string
		want string
	}{
		{"decs:1.0000", "no row in decs has the given key"},
		{"decs:-1.0000", "no row in decs has the given key"},
		{"flts:NaN", "no row in flts has the given key"},
		{"flts:Inf", "no row in flts has the given key"},
	} {
		out := rowpull(t, src, tt.seed)
		if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, tt.want) {
			t.Errorf("%s: code %d, stdout %q, stderr %q", tt.seed, out.code, out.stdout, out.stderr)
		}
	}
	if out := pull(t, src, "decs:0.9999"); !strings.Contains(out.stdout, "0.9999") {
		t.Errorf("valid boundary decimal did not match:\n%s", out.stdout)
	}
}

func TestKeylessAndForeignTables(t *testing.T) {
	needMySQL(t)
	other, _ := newDatabase(t, "CREATE TABLE far (id INT PRIMARY KEY); INSERT INTO far VALUES (1)")
	ddl := fmt.Sprintf(`
		CREATE TABLE by_unique (code VARCHAR(10) NOT NULL UNIQUE, maybe INT NULL UNIQUE);
		CREATE TABLE plain (code VARCHAR(10) NULL, note TEXT, extra JSON, FOREIGN KEY (code) REFERENCES by_unique (code));
		CREATE TABLE needs_far (id INT PRIMARY KEY, far_id INT NULL, FOREIGN KEY (far_id) REFERENCES %s.far (id));`, other)
	src, db := newDatabase(t, ddl)
	mustExec(t, db, `INSERT INTO by_unique VALUES ('a', NULL), ('b', NULL);
		INSERT INTO plain VALUES ('a', 'x', '{}'), ('a', 'x', '{}'), ('a', NULL, NULL), ('b', 'x', '{}');
		INSERT INTO needs_far VALUES (1, 1), (2, NULL);`)

	name, target := newDatabase(t, ddl)
	out := pull(t, src, "by_unique:a")
	mustExec(t, target, out.stdout)
	if got := counts(t, target, name); got["by_unique"] != 1 || got["plain"] != 3 {
		t.Errorf("got %v", got)
	}
	assertSameRows(t, target, src, name)
	if out := pull(t, src, "by_unique:a", "--max-children", "2"); !strings.Contains(out.stderr, "TRUNCATED") {
		t.Errorf("no truncation report for a table without a key: %s", out.stderr)
	}

	pull(t, src, "needs_far:2")
	if out := rowpull(t, src, "needs_far:1"); out.code != cli.ExitFailure || !strings.Contains(out.stderr, "another database") {
		t.Errorf("a parent in another database must be an error: code %d, %s", out.code, out.stderr)
	}
}

// A user with column grants must get an error, not a slice without columns.
func TestPartlyReadableTableIsAnError(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, "CREATE TABLE a (id INT PRIMARY KEY, secret INT); INSERT INTO a VALUES (1, 2)")
	user := prefix + "u"
	mustExec(t, db, fmt.Sprintf("CREATE USER %s IDENTIFIED BY 'columns_only'; GRANT SELECT (id) ON %s.a TO %s", user, src, user))
	t.Cleanup(func() { mustExec(t, admin(t), "DROP USER "+user) })
	out := rowpull(t, src, "a:1", "--dsn", dsn(user, "columns_only", src))
	if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, "every column must be readable") {
		t.Errorf("code %d, stdout %q, stderr %q", out.code, out.stdout, out.stderr)
	}
}

func TestSnapshotIsConsistentAndReadOnly(t *testing.T) {
	needMySQL(t)
	ctx := context.Background()
	src, db := newDatabase(t, "CREATE TABLE a (id INT PRIMARY KEY); INSERT INTO a VALUES (1)")
	// Root on purpose: the transaction itself must refuse to write.
	snap, err := mysqlsource.Open(ctx, dsn("root", "rowpull_throwaway", src))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	s, err := snap.Schema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "INSERT INTO a VALUES (2)")
	got, err := snap.Fetch(ctx, slice.Query{Table: s.Tables["a"], Cols: []int{0}, Keys: [][]schema.Value{{schema.Text("1")}, {schema.Text("2")}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 1 || len(got[1]) != 0 {
		t.Errorf("the snapshot sees a later change: %v", got)
	}
	n := number(t, db, `SELECT COUNT(*) FROM performance_schema.events_transactions_current e
		JOIN performance_schema.threads t USING (THREAD_ID)
		WHERE t.PROCESSLIST_DB = DATABASE() AND e.STATE = 'ACTIVE'
			AND e.ACCESS_MODE = 'READ ONLY' AND e.ISOLATION_LEVEL = 'REPEATABLE READ'`)
	if n != 1 {
		t.Errorf("got %d open READ ONLY, REPEATABLE READ transactions, want 1", n)
	}
}
