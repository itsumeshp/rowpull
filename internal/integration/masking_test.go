package integration

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
)

const maskKey = "test-key-0123456789abcdef0123456789"

var stableKey = map[string]string{mask.KeyVariable: maskKey}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func examplePolicy(t *testing.T) string { return writeFile(t, "policy.json", fixture.Policy) }

func maskedPull(t *testing.T, database string, extra map[string]string, args ...string) output {
	t.Helper()
	out := command(t, database, extra, args...)
	if out.code != cli.ExitOK {
		t.Fatalf("exit code %d: %s%s", out.code, out.stdout, out.stderr)
	}
	if strings.Contains(out.stderr+out.stdout, maskKey) {
		t.Fatal("the mask key is in the output")
	}
	return out
}

func strs(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		if s.Valid {
			out = append(out, s.String)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// forms lists the ways in which a value could show up in a file or a message.
func forms(value string) []string {
	h := hex.EncodeToString([]byte(value))
	inJSON, _ := json.Marshal(value)
	out := []string{value, h, strings.ToUpper(h), strings.Trim(string(inJSON), `"`),
		strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\x00", `\0`, "\x1a", `\Z`).Replace(value),
		// The form of mysql_real_escape_string, which the general log uses.
		strings.NewReplacer(`\`, `\\`, `'`, `\'`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\x00", `\0`, "\x1a", `\Z`).Replace(value),
		strings.ReplaceAll(value, `'`, `''`)}
	for _, word := range strings.Fields(value) {
		if len(word) >= 12 {
			out = append(out, word) // A long part is a leak as well.
		}
	}
	return out
}

// TestNoLeak searches everything that rowpull writes for every original value
// of every masked column, in every row of the slice.
func TestNoLeak(t *testing.T) {
	needMySQL(t)
	rel, pol := relationsFile(t), examplePolicy(t)
	p, err := policy.Parse(fixture.Policy)
	if err != nil {
		t.Fatal(err)
	}
	name, original := load(t, pull(t, source, "orders:48213", "--relations", rel).stdout)
	export := maskedPull(t, source, nil, "orders:48213", "--relations", rel, "--policy", pol)
	dry := maskedPull(t, source, nil, "orders:48213", "--relations", rel, "--policy", pol, "--dry-run")
	unmasked := pull(t, source, "orders:48213", "--relations", rel).stdout

	checked := map[string]int{}
	for table, columns := range loadSchema(t, original, name).Tables {
		for _, c := range columns.Columns {
			d, ok := p.Decision(table, c.Name)
			if c.Generated || !ok || !d.Masks() {
				continue
			}
			for _, value := range strs(t, original, fmt.Sprintf("SELECT %s FROM %s", schema.QuoteIdent(c.Name), schema.QuoteIdent(table))) {
				if len(value) < 4 || strings.HasPrefix(value, "0000-00-00") {
					continue // Too short to search for, or no information.
				}
				checked[table+"."+c.Name]++
				found := false
				for _, form := range forms(value) {
					found = found || strings.Contains(unmasked, form)
					for where, text := range map[string]string{"SQL": export.stdout, "stderr": export.stderr, "dry run": dry.stdout + dry.stderr} {
						if strings.Contains(text, form) {
							t.Errorf("%s.%s leaks into the %s as %q", table, c.Name, where, form)
						}
					}
				}
				if !found {
					t.Errorf("%s.%s: the search does not even find the value in the unmasked file, so it proves nothing", table, c.Name)
				}
			}
		}
	}
	for _, column := range []string{"users.name", "users.email", "users.phone", "users.date_of_birth", "users.last_ip", "users.api_token",
		"users.support_notes", "users.created_at", "addresses.line1", "addresses.city", "comments.body", "type_samples.c_varchar",
		"type_samples.c_latin1", "type_samples.c_text", "type_samples.c_json", "type_samples.c_blob", "type_samples.c_varbinary", "type_samples.c_date"} {
		if checked[column] == 0 {
			t.Errorf("%s was not searched for", column)
		}
	}
	if !strings.Contains(export.stdout, "pseudonymised, not anonymous") || strings.Contains(export.stdout+export.stderr, "UNMASKED") {
		t.Error("the output does not describe its masking correctly")
	}
	if !strings.Contains(unmasked, "the data is not masked") {
		t.Error("the unmasked file does not say so")
	}
}

func TestMaskedSliceLoads(t *testing.T) {
	needMySQL(t)
	rel, pol := relationsFile(t), examplePolicy(t)
	out := maskedPull(t, source, stableKey, "orders:48213", "--relations", rel, "--policy", pol)
	name, db := load(t, out.stdout)
	if got := counts(t, db, name); !maps.Equal(got, mainSlice) {
		t.Errorf("row counts\ngot  %v\nwant %v", got, mainSlice)
	}
	assertNoOrphans(t, db, virtualChecks...)
	assertKeptColumnsMatch(t, db, source, name, fixture.Policy)
	for query, want := range map[string]int{
		"SELECT COUNT(*) FROM users WHERE email LIKE 'u%@example.test' AND phone LIKE '+999%'": 5,
		"SELECT COUNT(DISTINCT name) FROM users":                                               5,
		"SELECT COUNT(*) FROM addresses WHERE city = 'Sample City' AND line1 LIKE '% Street'":  3,
		"SELECT COUNT(*) FROM type_samples WHERE id = 3 AND c_text IS NULL AND c_blob IS NULL": 1,
		"SELECT COUNT(*) FROM type_samples WHERE id = 2 AND c_text = '' AND c_varchar = ''":    1,
	} {
		if got := number(t, db, query); got != want {
			t.Errorf("%s: got %d, want %d", query, got, want)
		}
	}
	if again := maskedPull(t, source, stableKey, "orders:48213", "--relations", rel, "--policy", pol); again.stdout != out.stdout {
		t.Error("the same key gave another file")
	}
	other := map[string]string{mask.KeyVariable: maskKey + "x"}
	if again := maskedPull(t, source, other, "orders:48213", "--relations", rel, "--policy", pol); again.stdout == out.stdout {
		t.Error("another key gave the same file")
	}
	if a, b := maskedPull(t, source, nil, "users:501", "--depth", "0", "--policy", pol), maskedPull(t, source, nil, "users:501", "--depth", "0", "--policy", pol); a.stdout == b.stdout {
		t.Error("two runs without a key gave the same file")
	}
}

// assertKeptColumnsMatch compares all kept columns with the source, as a set of
// rows for each table.
func assertKeptColumnsMatch(t *testing.T, db *sql.DB, sourceName, targetName string, policyText []byte) {
	t.Helper()
	p, err := policy.Parse(policyText)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "SET SESSION time_zone = '+00:00'")
	for name, table := range loadSchema(t, db, targetName).Tables {
		var exprs []string
		for _, c := range table.Columns {
			if d, _ := p.Decision(name, c.Name); d.Action != mask.Keep {
				continue
			}
			e := schema.QuoteIdent(c.Name)
			switch c.Kind {
			case schema.KindFloat:
				e = "CAST(" + e + " * 1e0 AS CHAR)"
			case schema.KindJSON:
				e = "CAST(" + e + " AS CHAR)"
			case schema.KindBit:
				e = "CAST(" + e + " AS UNSIGNED)"
			default:
				e = "CAST(" + e + " AS BINARY)"
			}
			exprs = append(exprs, "COALESCE(HEX("+e+"), 'NULL')")
		}
		query := "SELECT CONCAT_WS('|', " + strings.Join(exprs, ", ") + ") FROM %s." + schema.QuoteIdent(name)
		original := map[string]int{}
		for _, line := range strs(t, db, fmt.Sprintf(query, sourceName)) {
			original[line]++
		}
		for _, line := range strs(t, db, fmt.Sprintf(query, targetName)) {
			if original[line]--; original[line] < 0 {
				t.Errorf("%s: the kept columns of a row are not in the source", name)
			}
		}
	}
}

// TestFailsClosed breaks the example policy in every way. No attempt may write
// a file, touch an existing one, or print anything that looks like SQL.
func TestFailsClosed(t *testing.T) {
	needMySQL(t)
	edit := func(old, new string) []byte {
		text := string(fixture.Policy)
		if strings.Count(text, old) != 1 {
			t.Fatalf("%q is not exactly once in the example policy", old)
		}
		return []byte(strings.Replace(text, old, new, 1))
	}
	const email = `"email": "email",`
	tests := []struct {
		name   string
		policy []byte
		want   string
	}{
		{"missing column", edit(email, ``), "missing: users.email"},
		{"review", edit(email, `"email": "review",`), "review: users.email"},
		{"unknown action", edit(email, `"email": "scramble",`), "unknown action"},
		{"stale column", edit(email, email+` "gone": "keep",`), "stale: users.gone"},
		{"stale table", edit(`"tables": {`, `"tables": {"gone": {},`), "stale: gone"},
		{"duplicate key", edit(email, email+` "email": "keep",`), "duplicate key"},
		{"unknown field", edit(email, `"email": {"action": "email", "note": "x"},`), "unknown field"},
		{"not JSON", []byte("{"), "invalid JSON"},
		{"mask does not fit", edit(`"api_token": "hash",`, `"api_token": "redact",`), "invalid: users.api_token"},
		{"fixed text outside the charset", edit(`"c_latin1": "person_name"`, `"c_latin1": {"action": "fixed", "value": "नाम"}`), "charset latin1"},
		{"half of a key group", edit(`"coupon_code": "keep"`, `"coupon_code": "hash"`), "joins break"},
		{"polymorphic type masked", edit(`"commentable_type": "keep"`, `"commentable_type": "hash"`), "polymorphic type column must be keep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.sql")
			args := []string{"orders:48213", "--relations", relationsFile(t), "--policy", writeFile(t, "p.json", tt.policy)}
			for _, existing := range []string{"", "-- Slice written by rowpull. precious"} {
				if existing != "" {
					if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				out := command(t, source, nil, append(slices.Clone(args), "--out", path)...)
				if out.code == cli.ExitOK || !strings.Contains(out.stderr, tt.want) {
					t.Fatalf("code %d, stderr %q", out.code, out.stderr)
				}
				got, err := os.ReadFile(path)
				if existing == "" && !os.IsNotExist(err) || existing != "" && string(got) != existing {
					t.Errorf("the failed run changed the output file: %q, %v", got, err)
				}
				if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".rowpull-*")); len(left) != 0 {
					t.Errorf("temporary files left: %v", left)
				}
			}
			if out := command(t, source, nil, args...); out.code == cli.ExitOK || out.stdout != "" {
				t.Errorf("a failed export wrote to stdout: code %d, %q", out.code, out.stdout)
			}
			if out := command(t, source, nil, append(args, "--dry-run")...); out.code == cli.ExitOK {
				t.Error("a dry run must fail when the export would")
			}
			check := append([]string{"policy", "check"}, args[1:]...)
			if out := command(t, source, nil, check...); out.code != cli.ExitFailure || !strings.Contains(out.stdout+out.stderr, tt.want) {
				t.Errorf("policy check: code %d, %q, %q", out.code, out.stdout, out.stderr)
			}
		})
	}

	t.Run("no policy", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.sql")
		out := command(t, source, nil, "orders:48213", "--out", path)
		if _, err := os.Stat(path); out.code != cli.ExitUsage || out.stdout != "" || !os.IsNotExist(err) || !strings.Contains(out.stderr, "policy init") {
			t.Errorf("code %d, stdout %q, stderr %q, %v", out.code, out.stdout, out.stderr, err)
		}
	})
	t.Run("short key", func(t *testing.T) {
		out := command(t, source, map[string]string{mask.KeyVariable: "hunter2"}, "orders:48213", "--policy", examplePolicy(t))
		if out.code == cli.ExitOK || out.stdout != "" || strings.Contains(out.stderr, "hunter2") {
			t.Errorf("code %d, stdout %q, stderr %q", out.code, out.stdout, out.stderr)
		}
	})
}

// A column added after the review must block the export, but only for slices
// that contain the table.
func TestNewColumnBlocks(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, `CREATE TABLE a (id INT PRIMARY KEY); CREATE TABLE b (id INT PRIMARY KEY);
		INSERT INTO a VALUES (1); INSERT INTO b VALUES (1)`)
	path := filepath.Join(t.TempDir(), "p.json")
	maskedPull(t, src, nil, "policy", "init", "--policy", path)
	maskedPull(t, src, nil, "policy", "check", "--policy", path)
	maskedPull(t, src, nil, "a:1", "--policy", path)

	mustExec(t, db, "ALTER TABLE a ADD COLUMN ssn VARCHAR(20) DEFAULT 'SECRETVALUE'")
	out := command(t, src, nil, "a:1", "--policy", path)
	if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, "missing: a.ssn") || strings.Contains(out.stderr, "SECRETVALUE") {
		t.Errorf("code %d, stdout %q, stderr %q", out.code, out.stdout, out.stderr)
	}
	maskedPull(t, src, nil, "b:1", "--policy", path)
	if out := command(t, src, nil, "policy", "check", "--policy", path); out.code != cli.ExitFailure || !strings.Contains(out.stdout, "missing: a.ssn") {
		t.Errorf("policy check: code %d, %q", out.code, out.stdout)
	}
	dry := command(t, src, nil, "a:1", "--policy", path, "--dry-run")
	if dry.code != cli.ExitFailure || !strings.Contains(dry.stdout, "BLOCKING:\n  missing: a.ssn") {
		t.Errorf("dry run: code %d, %q", dry.code, dry.stdout)
	}
}

func TestPolicyInitMerges(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, "CREATE TABLE people (id INT PRIMARY KEY, email VARCHAR(100), name VARCHAR(100), old INT)")
	path := filepath.Join(t.TempDir(), "p.json")
	out := maskedPull(t, src, nil, "policy", "init", "--policy", path)
	if !strings.Contains(out.stdout, "added: people.name: person_name") {
		t.Errorf("stdout %q", out.stdout)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The reviewer changes one entry and uses another layout.
	edited := strings.Replace(strings.Replace(string(data), `"email": "email"`, `"email":   "keep"`, 1), "\n    ", "\n", 1)
	if err := os.WriteFile(path, []byte(edited), 0o640); err != nil {
		t.Fatal(err)
	}
	maskedPull(t, src, nil, "policy", "init", "--policy", path)
	if same, _ := os.ReadFile(path); string(same) != edited {
		t.Error("a run without new columns must not touch the file")
	}

	mustExec(t, db, "ALTER TABLE people DROP COLUMN old, ADD COLUMN phone VARCHAR(20), ADD COLUMN blurb VARCHAR(20)")
	out = maskedPull(t, src, nil, "policy", "init", "--policy", path)
	for _, want := range []string{"added: people.phone: phone", "added: people.blurb: review", "stale: people.old", "review: people.blurb"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("missing %q in %q", want, out.stdout)
		}
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := policy.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := p.Decision("people", "email"); d.Action != mask.Keep {
		t.Errorf("the edited decision became %s", d.Action)
	}

	if err := os.WriteFile(path, []byte(`{"broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := command(t, src, nil, "policy", "init", "--policy", path); out.code == cli.ExitOK {
		t.Error("init must not replace a policy that it cannot read")
	}
	if left, _ := os.ReadFile(path); string(left) != `{"broken` {
		t.Error("init changed a policy that it cannot read")
	}
}

// Keys can be personal data too. The masks must follow every kind of relation,
// also where the two sides differ in case.
func TestMaskedKeysStillJoin(t *testing.T) {
	needMySQL(t)
	const ddl = `
		CREATE TABLE people (country INT, tax_no VARCHAR(30) COLLATE utf8mb4_unicode_ci, boss_country INT, boss_no VARCHAR(30) COLLATE utf8mb4_unicode_ci,
			mail VARCHAR(80) NOT NULL UNIQUE, badge BIGINT UNSIGNED NOT NULL UNIQUE, raw BINARY(16) NOT NULL UNIQUE,
			PRIMARY KEY (country, tax_no), FOREIGN KEY (boss_country, boss_no) REFERENCES people (country, tax_no));
		CREATE TABLE claims (id INT PRIMARY KEY, country INT, tax_no VARCHAR(30) COLLATE utf8mb4_unicode_ci,
			FOREIGN KEY (country, tax_no) REFERENCES people (country, tax_no));
		CREATE TABLE visits (id INT PRIMARY KEY, mail VARCHAR(40), badge BIGINT UNSIGNED, raw BINARY(16));
		CREATE TABLE files (id INT PRIMARY KEY, owner_type VARCHAR(20), owner_id BIGINT UNSIGNED);
		CREATE TABLE badges (no BIGINT UNSIGNED PRIMARY KEY);`
	const relations = `{"foreign_keys": [
			{"table": "visits", "columns": ["mail"], "references": {"table": "people", "columns": ["mail"]}},
			{"table": "visits", "columns": ["raw"], "references": {"table": "people", "columns": ["raw"]}},
			{"table": "visits", "columns": ["badge"], "references": {"table": "badges", "columns": ["no"]}},
			{"table": "people", "columns": ["badge"], "references": {"table": "badges", "columns": ["no"]}}],
		"polymorphic": [{"table": "files", "type_column": "owner_type", "id_column": "owner_id", "types": {"Badge": "badges"}}]}`
	const pol = `{"version": 1, "tables": {
		"people": {"country": "keep", "tax_no": "hash", "boss_country": "keep", "boss_no": "hash", "mail": "email", "badge": "hash", "raw": "hash"},
		"claims": {"id": "keep", "country": "keep", "tax_no": "hash"},
		"visits": {"id": "keep", "mail": "email", "badge": "hash", "raw": "hash"},
		"files": {"id": "keep", "owner_type": "keep", "owner_id": "hash"},
		"badges": {"no": "hash"}}}`
	src, db := newDatabase(t, ddl)
	mustExec(t, db, `SET foreign_key_checks = 0;
		INSERT INTO badges VALUES (880001), (880002), (18446744073709551615);
		INSERT INTO people VALUES
			(1, 'Tax-Boß', NULL, NULL, 'Boss@Corp.test', 880001, x'00112233445566778899AABBCCDDEE01'),
			(1, 'TAX-ANN  ', 1, 'tax-boss', 'ann@corp.test', 880002, x'00112233445566778899AABBCCDDEE02'),
			(2, 'tax-self', 2, 'TAX-SELF', 'self@corp.test', 18446744073709551615, x'00112233445566778899AABBCCDDEE03');
		INSERT INTO claims VALUES (1, 1, 'tax-ann'), (2, 1, 'Tax-Ann '), (3, 2, 'Tax-Self');
		INSERT INTO visits VALUES (1, 'ANN@corp.test', 880002, x'00112233445566778899AABBCCDDEE02'), (2, NULL, NULL, NULL);
		INSERT INTO files VALUES (1, 'Badge', 880002), (2, 'Badge', 18446744073709551615);`)
	relPath, polPath := writeFile(t, "r.json", []byte(relations)), writeFile(t, "p.json", []byte(pol))
	virtual := []string{
		orphanQuery("visits", "people", "p.mail = c.mail", "c.mail IS NOT NULL"),
		orphanQuery("visits", "people", "p.raw = c.raw", "c.raw IS NOT NULL"),
		orphanQuery("visits", "badges", "p.no = c.badge", "c.badge IS NOT NULL"),
		orphanQuery("people", "badges", "p.no = c.badge", "TRUE"),
		orphanQuery("files", "badges", "p.no = c.owner_id", "TRUE"),
	}
	for _, tt := range []struct {
		seed string
		want map[string]int
	}{
		{"badges:880002", map[string]int{"badges": 2, "people": 2, "visits": 1, "files": 1, "claims": 2}},
		{"claims:3", map[string]int{"badges": 1, "people": 1, "claims": 1}},
		{"claims:1", map[string]int{"badges": 2, "people": 2, "claims": 1}},
	} {
		name, target := newDatabase(t, ddl)
		out := maskedPull(t, src, stableKey, tt.seed, "--relations", relPath, "--policy", polPath)
		mustExec(t, target, out.stdout)
		if got := counts(t, target, name); !maps.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.seed, got, tt.want)
		}
		assertNoOrphans(t, target, virtual...)
		low := strings.ToLower(out.stdout)
		for _, secret := range []string{"tax-", "corp.test", "88000", "18446744073709551615", "00112233445566"} {
			if strings.Contains(low, secret) {
				t.Errorf("%s: %q leaks", tt.seed, secret)
			}
		}
		// The file must not give the order of the hidden keys away either: with
		// real foreign key checks the same data must load as well.
		if n := number(t, target, "SELECT COUNT(*) FROM people WHERE boss_no IS NOT NULL AND NOT EXISTS (SELECT 1 FROM (SELECT * FROM people) b WHERE b.country = people.boss_country AND b.tax_no = people.boss_no)"); n != 0 {
			t.Errorf("%s: %d people lost their boss", tt.seed, n)
		}
	}
}

// A mask must never produce a file that MySQL refuses. Each case is refused
// before anything is written, or it loads.
func TestMasksThatCannotLoad(t *testing.T) {
	needMySQL(t)
	tests := []struct {
		name, ddl, rows, action, want string // An empty want means that it loads.
	}{
		{"collision in a tiny unique column", "v CHAR(1) UNIQUE", "('a'),('b'),('c'),('d'),('e'),('f'),('g'),('h'),('i'),('j'),('k'),('l'),('m'),('n'),('o'),('p'),('q'),('r'),('s'),('t'),('u'),('w'),('x'),('y')", `"hash"`, "collide in unique index v"},
		{"collision in a prefix index", "v VARCHAR(80), UNIQUE KEY pre (v(2))", "('aa'),('bb'),('cc')", `{"action": "fixed", "value": "zz"}`, "unique index pre"},
		{"collision through an expression index", "v VARCHAR(80), w INT DEFAULT 1, UNIQUE KEY fx ((LEFT(v, 1)), w)", "('a'),('b')", `"email"`, "collide in unique index fx"},
		{"collision through a generated column", "v VARCHAR(80), w INT DEFAULT 1, g VARCHAR(90) AS (CONCAT(LEFT(v, 1), '''x')), UNIQUE KEY gx (g, w)", "('a'),('b')", `"email"`, "collide in unique index gx"},
		{"unique lower case column", "v VARCHAR(80), g VARCHAR(80) AS (LOWER(v)) STORED UNIQUE", "('A@x.test'),('b@x.test'),(NULL),(NULL)", `"email"`, ""},
		{"generated column too long", "v VARCHAR(80), g VARCHAR(12) AS (CONCAT('g', v))", "('a'),('b')", `"email"`, "generated column g too long"},
		{"generated column on a generated column", "v VARCHAR(80), g VARCHAR(80) AS (UPPER(v)), h CHAR(3) AS (CONCAT(g, '!'))", "('a')", `"hash"`, "generated column h too long"},
		{"NOT NULL generated column", "v VARCHAR(80) NULL, g VARCHAR(80) AS (v) STORED NOT NULL", "('a')", `"null"`, "generated column g NULL"},
		{"check constraint", "v VARCHAR(80), CONSTRAINT mails CHECK (v LIKE '%@corp.test')", "('a@corp.test')", `"email"`, "CHECK constraint mails"},
		{"check constraint that holds", "v VARCHAR(80), CHECK (v LIKE '%@%')", "('a@corp.test')", `"email"`, ""},
		{"unique NULLs", "v VARCHAR(80) UNIQUE", "('a'),('b')", `"null"`, ""},
		{"two rows, one unique column with others", "v VARCHAR(80), w INT DEFAULT 1, UNIQUE KEY two (v, w)", "('a'),('b')", `"redact"`, "collide in unique index two"},
		{"utf16 column", "v VARCHAR(30) CHARACTER SET utf16 UNIQUE", "('नाम'),('é')", `"email"`, ""},
		{"latin1 column with bin collation", "v VARCHAR(30) CHARACTER SET latin1 COLLATE latin1_bin UNIQUE", "('É'),('é'),('')", `"hash"`, ""},
		{"collation where u and v are equal", "v VARCHAR(30) COLLATE utf8mb4_la_0900_ai_ci UNIQUE", "('a'),('b')", `"hash"`, ""},
		{"JSON", "v JSON", `('{"a": "SECRETVALUE"}'),(NULL)`, `"redact"`, ""},
		{"enum", "v ENUM('a','b''c')", "('a')", `{"action": "fixed", "value": "b'c"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ddl := "CREATE TABLE top (id INT PRIMARY KEY); CREATE TABLE t (id INT AUTO_INCREMENT PRIMARY KEY, top_id INT DEFAULT 1, FOREIGN KEY (top_id) REFERENCES top (id), " + tt.ddl + ")"
			src, db := newDatabase(t, ddl)
			mustExec(t, db, "INSERT INTO top VALUES (1); INSERT INTO t (v) VALUES "+tt.rows)
			extra := ""
			if strings.Contains(tt.ddl, "w INT") {
				extra = `, "w": "keep"`
			}
			pol := writeFile(t, "p.json", []byte(`{"version": 1, "tables": {"top": {"id": "keep"}, "t": {"id": "keep", "top_id": "keep", "v": `+tt.action+extra+`}}}`))
			out := command(t, src, stableKey, "top:1", "--policy", pol)
			if tt.want != "" {
				if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, tt.want) {
					t.Errorf("code %d, stdout %q, stderr %q", out.code, out.stdout, out.stderr)
				}
				return
			}
			if out.code != cli.ExitOK {
				t.Fatalf("code %d, stderr %q", out.code, out.stderr)
			}
			_, target := newDatabase(t, ddl)
			mustExec(t, target, out.stdout)
			if a, b := number(t, db, "SELECT COUNT(*) FROM t"), number(t, target, "SELECT COUNT(*) FROM t"); a != b {
				t.Errorf("loaded %d rows of %d", b, a)
			}
			if strings.Contains(out.stdout, "SECRETVALUE") {
				t.Error("the original value leaks")
			}
		})
	}
}

func TestMixedCaseColumnExpressions(t *testing.T) {
	needMySQL(t)
	const ddl = `CREATE TABLE top (id INT PRIMARY KEY);
		CREATE TABLE t (
			id INT AUTO_INCREMENT PRIMARY KEY,
			top_id INT DEFAULT 1,
			Email VARCHAR(80) NOT NULL,
			FullName VARCHAR(80) NOT NULL,
			Note VARCHAR(80) NOT NULL,
			GenOne VARCHAR(80) AS (CONCAT('g', ` + "`fullname`" + `)) VIRTUAL,
			GenTwo CHAR(5) AS (UPPER(` + "`genone`" + `)) VIRTUAL,
			FOREIGN KEY (top_id) REFERENCES top (id),
			UNIQUE KEY fx ((LEFT(` + "`email`" + `, 1))),
			CONSTRAINT mails CHECK (` + "`email`" + ` LIKE '%@corp.test')
		)`
	src, db := newDatabase(t, ddl)
	mustExec(t, db, "INSERT INTO top VALUES (1); INSERT INTO t (Email, FullName, Note) VALUES ('a@corp.test', 'Ann', 'private 1'), ('b@corp.test', 'Bob', 'private 2')")

	for _, tt := range []struct {
		name   string
		policy string
		want   string
	}{
		{
			"check constraint on mixed-case column",
			`{"version": 1, "tables": {"top": {"id": "keep"}, "t": {"id": "keep", "top_id": "keep", "Email": "email", "FullName": "keep", "Note": "redact"}}}`,
			"CHECK constraint mails",
		},
		{
			"generated column too long through chained mixed-case column",
			`{"version": 1, "tables": {"top": {"id": "keep"}, "t": {"id": "keep", "top_id": "keep", "Email": "keep", "FullName": "hash", "Note": "redact"}}}`,
			"generated column GenTwo too long",
		},
		{
			"constant mask on mixed-case functional unique index",
			`{"version": 1, "tables": {"top": {"id": "keep"}, "t": {"id": "keep", "top_id": "keep", "Email": "redact", "FullName": "keep", "Note": "keep"}}}`,
			"unique index fx",
		},
		{
			"unrelated column can use constant mask",
			`{"version": 1, "tables": {"top": {"id": "keep"}, "t": {"id": "keep", "top_id": "keep", "Email": "keep", "FullName": "keep", "Note": "redact"}}}`,
			"",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pol := writeFile(t, "p.json", []byte(tt.policy))
			out := command(t, src, stableKey, "top:1", "--policy", pol)
			if tt.want != "" {
				if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, tt.want) {
					t.Errorf("code %d, stdout %q, stderr %q, want %q", out.code, out.stdout, out.stderr, tt.want)
				}
				return
			}
			if out.code != cli.ExitOK {
				t.Fatalf("code %d, stderr %q", out.code, out.stderr)
			}
			_, target := newDatabase(t, ddl)
			mustExec(t, target, out.stdout)
			if n := number(t, target, "SELECT COUNT(*) FROM t WHERE Note = '[redacted]'"); n != 2 {
				t.Errorf("loaded %d redacted rows, want 2", n)
			}
		})
	}
}
