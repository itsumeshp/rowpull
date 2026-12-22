package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
)

// wikiSchema has the shape of a real Laravel app: no foreign keys at all, one
// table with the key (id, type), and relations that only the code knows.
const wikiSchema = `
CREATE TABLE users (id INT PRIMARY KEY, name VARCHAR(50), created_at DATETIME, external_auth_id VARCHAR(50));
CREATE TABLE entities (id INT, type VARCHAR(20), title VARCHAR(50), book_id INT, created_by INT, created_at DATETIME, PRIMARY KEY (id, type));
CREATE TABLE page_data (page_id INT PRIMARY KEY, content TEXT);
CREATE TABLE tags (id INT PRIMARY KEY, entity_id INT, entity_type VARCHAR(20), value VARCHAR(50), created_at DATETIME);
CREATE TABLE role_user (role_id INT, user_id INT, PRIMARY KEY (role_id, user_id));
CREATE TABLE roles (id INT PRIMARY KEY, name VARCHAR(50));
CREATE TABLE likes (id INT PRIMARY KEY, likeable_id INT, likeable_type VARCHAR(80));
INSERT INTO users VALUES (1, 'Zebra Person', '2024-01-01', 'zebra-external'), (2, 'Other Person', '2024-01-01', '');
INSERT INTO entities VALUES (5, 'book', 'Zebra book', NULL, 1, '2024-01-01'), (7, 'page', 'Zebra page', 5, 1, '2024-01-01');
INSERT INTO page_data VALUES (7, 'Zebra text');
INSERT INTO tags VALUES (1, 7, 'page', 'zebra', '2024-01-01'), (2, 5, 'book', 'zebra', '2024-01-01');
INSERT INTO roles VALUES (3, 'admin');
INSERT INTO role_user VALUES (3, 1);
INSERT INTO likes VALUES (1, 1, 'App\\Models\\User'), (2, 3, 'role'), (3, 9, 'Zebra Person lives here');`

func TestUndeclaredRelations(t *testing.T) {
	needMySQL(t)
	name, _ := newDatabase(t, wikiSchema)
	const seed = "entities:id=7,type=page"

	out := pull(t, name, seed)
	for _, want := range []string{
		"collected 1 row(s)", "INCOMPLETE. 4 column(s)", "entities(book_id) -> entities(id)", "entities(created_by) -> users(id)",
		"page_data(page_id) -> entities(id)", "tags(entity_id, entity_type) -> entities(id, type)", "rowpull relations suggest",
	} {
		if !strings.Contains(out.stderr, want) {
			t.Errorf("no %q in:\n%s", want, out.stderr)
		}
	}
	if dry := pull(t, name, "--dry-run", seed); !strings.Contains(dry.stderr, "INCOMPLETE. 4 column(s)") {
		t.Errorf("no warning in a dry run:\n%s", dry.stderr)
	}
	target := filepath.Join(t.TempDir(), "slice.sql")
	strict := rowpull(t, name, "--strict-relations", "--out", target, seed)
	if strict.code != cli.ExitFailure || !strings.Contains(strict.stderr, "nothing was exported") {
		t.Errorf("strict: exit %d\n%s", strict.code, strict.stderr)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Error("strict mode wrote a file")
	}

	list := command(t, name, nil, "relations", "suggest")
	if list.code != cli.ExitOK {
		t.Fatal(list.stderr)
	}
	for _, want := range []string{
		"page_data(page_id) -> entities(id)  [clear: 1 of 1 sampled values exist in entities]",
		"likes(likeable_id, likeable_type) -> roles(id) or users(id)", "do not look like type names", "users(external_auth_id) -> ?",
	} {
		if !strings.Contains(list.stderr, want) {
			t.Errorf("no %q in:\n%s", want, list.stderr)
		}
	}
	if strings.Contains(strings.ToLower(list.stderr+list.stdout), "zebra") {
		t.Errorf("shows row values:\n%s%s", list.stderr, list.stdout)
	}

	// The draft works as it is, and nothing is left to warn about.
	draft := writeFile(t, "relations.json", []byte(list.stdout))
	full := pull(t, name, "--strict-relations", "--relations", draft, seed)
	if strings.Contains(full.stderr, "INCOMPLETE") {
		t.Errorf("still warns:\n%s", full.stderr)
	}
	if !strings.Contains(full.stderr, "collected 5 row(s)") { // Two entities, the page data, a tag and the user.
		t.Errorf("got:\n%s", full.stderr)
	}
	again := command(t, name, nil, "relations", "suggest", "--relations", draft)
	if again.stdout != list.stdout || !strings.Contains(again.stderr, "0 possible relation(s)") {
		t.Errorf("the second draft differs:\n%s%s", again.stderr, again.stdout)
	}
}

func TestIgnoredRelations(t *testing.T) {
	needMySQL(t)
	name, _ := newDatabase(t, wikiSchema)
	file := writeFile(t, "relations.json", []byte(`{"ignore": [{"table": "entities", "columns": ["book_id", "created_by"]},
		{"table": "page_data", "columns": ["page_id"]}, {"table": "tags", "columns": ["entity_id", "entity_type"]}]}`))
	out := pull(t, name, "--strict-relations", "--relations", file, "entities:id=7,type=page")
	if strings.Contains(out.stderr, "INCOMPLETE") || !strings.Contains(out.stderr, "collected 1 row(s)") {
		t.Errorf("got:\n%s", out.stderr)
	}
}

// Rows that are only there as a parent never bring their children, so tables that
// refer to them are not missing.
func TestNoWarningForChildrenOfParents(t *testing.T) {
	needMySQL(t)
	name, _ := newDatabase(t, `
		CREATE TABLE users (id INT PRIMARY KEY);
		CREATE TABLE posts (id INT PRIMARY KEY, user_id INT, FOREIGN KEY (user_id) REFERENCES users (id));
		CREATE TABLE logins (id INT PRIMARY KEY, user_id INT);
		INSERT INTO users VALUES (1); INSERT INTO posts VALUES (1, 1); INSERT INTO logins VALUES (1, 1);`)
	if out := pull(t, name, "posts:1"); strings.Contains(out.stderr, "INCOMPLETE") {
		t.Errorf("got:\n%s", out.stderr)
	}
	if out := pull(t, name, "users:1"); !strings.Contains(out.stderr, "logins(user_id) -> users(id)") {
		t.Errorf("got:\n%s", out.stderr)
	}
}

func TestPolicyRules(t *testing.T) {
	needMySQL(t)
	name, db := newDatabase(t, wikiSchema)
	path := filepath.Join(t.TempDir(), "policy.json")
	out := command(t, name, nil, "policy", "init", "--policy", path)
	if out.code != cli.ExitOK || !strings.Contains(out.stdout, "added: rule created_at: review, one decision for 3 columns") {
		t.Fatalf("got:\n%s%s", out.stdout, out.stderr)
	}
	export := func() output { return command(t, name, nil, "--policy", path, "entities:id=7,type=page") }
	if got := export(); got.code == cli.ExitOK || !strings.Contains(got.stderr, "review: rule created_at") {
		t.Fatalf("an undecided rule must block: %d\n%s", got.code, got.stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), `"review"`, `"keep"`)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func() output { return command(t, name, nil, "policy", "check", "--policy", path) }
	if got := check(); got.code != cli.ExitOK || !strings.Contains(got.stdout, "rule: created_at=keep covers 3 column(s)") {
		t.Fatalf("got %d\n%s%s", got.code, got.stdout, got.stderr)
	}
	if got := export(); got.code != cli.ExitOK || !strings.Contains(got.stdout, "Zebra page") {
		t.Fatalf("got %d\n%s", got.code, got.stderr)
	}

	// A new table blocks until init has listed it. The rule then covers it, and
	// init says so. A risky column does not follow a rule.
	mustExec(t, db, "CREATE TABLE invoices (id INT PRIMARY KEY, created_at DATETIME)")
	if got := check(); got.code == cli.ExitOK || !strings.Contains(got.stdout, "missing: invoices.created_at: the table is new") {
		t.Fatalf("got %d\n%s", got.code, got.stdout)
	}
	got := command(t, name, nil, "policy", "init", "--policy", path)
	if !strings.Contains(got.stdout, "added: table invoices: decided by rules, check that they fit: created_at=keep") {
		t.Errorf("got:\n%s", got.stdout)
	}
	if got := check(); got.code != cli.ExitOK {
		t.Errorf("got:\n%s", got.stdout)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Count(text, "\n") + 3; strings.Count(string(after), "\n") != want {
		t.Errorf("init changed more than the new table:\n%s", fmt.Sprint(string(after)))
	}
}
