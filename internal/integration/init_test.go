package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// typist answers one question per read, like a terminal. before runs ahead of an
// answer and can do what happens meanwhile, such as Ctrl+C.
type typist struct {
	answers []string
	before  map[int]func()
	turn    int
}

func (k *typist) Read(p []byte) (int, error) {
	if fn := k.before[k.turn]; fn != nil {
		fn()
	}
	if k.turn >= len(k.answers) {
		return 0, io.EOF
	}
	k.turn++
	return copy(p, k.answers[k.turn-1]+"\n"), nil
}

type project struct {
	t        *testing.T
	dir      string
	database string
	env      map[string]string
	piped    bool // Stdout is not a screen.
}

// newProjectDir makes an empty git repository. Without git, a folder with the
// right name is enough for everything except the tip about .gitignore.
func newProjectDir(t *testing.T, database string) *project {
	needMySQL(t)
	dir := t.TempDir()
	if err := exec.Command("git", "init", "-q", dir).Run(); err != nil {
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &project{t: t, dir: dir, database: database, env: map[string]string{}}
}

// run executes the command. A nil typist means that there is no terminal.
func (p *project) run(in *typist, args ...string) output {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return p.runContext(ctx, in, args...)
}

func (p *project) runContext(ctx context.Context, in *typist, args ...string) output {
	p.t.Helper()
	var stdout, stderr bytes.Buffer
	env := cli.Env{Stdout: &stdout, Stderr: &stderr, Dir: p.dir, StdoutTerminal: !p.piped, Getenv: func(name string) string {
		if v, ok := p.env[name]; ok {
			return v
		}
		if name == "ROWPULL_DSN" {
			return readerDSN(p.database)
		}
		return ""
	}}
	if in != nil {
		env.Interactive, env.Stdin = true, in
	}
	code := cli.RunEnv(ctx, args, env)
	out := output{code, stdout.String(), stderr.String()}
	for _, secret := range []string{"throwaway", "asha@example.test", "Asha Example", "+1 555 0100 501"} {
		if strings.Contains(out.stdout+out.stderr, secret) {
			p.t.Errorf("%v shows %q:\n%s%s", args, secret, out.stdout, out.stderr)
		}
	}
	return out
}

func (p *project) file() *config.File {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, config.Name))
	if err != nil {
		p.t.Fatal(err)
	}
	if bytes.Contains(data, []byte("throwaway")) || bytes.Contains(data, []byte("33306")) || bytes.Contains(data, []byte("asha")) {
		p.t.Errorf("the file holds a secret or data:\n%s", data)
	}
	f, err := config.Parse(data)
	if err != nil {
		p.t.Fatal(err)
	}
	return f
}

func (p *project) has(name string) bool {
	_, err := os.Stat(filepath.Join(p.dir, name))
	return err == nil
}

func expect(t *testing.T, out output, code int, texts ...string) {
	t.Helper()
	if out.code != code {
		t.Fatalf("exit code %d, want %d:\n%s%s", out.code, code, out.stdout, out.stderr)
	}
	for _, text := range texts {
		if !strings.Contains(out.stdout+out.stderr, text) {
			t.Errorf("no %q in:\n%s%s", text, out.stdout, out.stderr)
		}
	}
}

// The pages for orders:48213 are the links, times, types, names, text and personal.
func answers(list ...string) *typist { return &typist{answers: list} }

func setUp(t *testing.T) *project {
	t.Helper()
	p := newProjectDir(t, source)
	expect(t, p.run(answers("", "k", "k", "", "", "", "n"), "init", "orders:48213"), cli.ExitOK, "saved rowpull.json", "next: rowpull orders:48213")
	return p
}

func TestInitThenDailyCommand(t *testing.T) {
	p := setUp(t)
	f := p.file()
	if len(f.Relations.Polymorphic) != 1 {
		t.Errorf("the accepted relation is missing: %+v", f.Relations)
	}
	users := f.Policy.Tables["users"]
	if users["created_at"].Action != mask.Keep || users["email"].Action != mask.Email {
		t.Errorf("users: %+v", users)
	}
	if len(f.Policy.Tables) != 15 {
		t.Errorf("init with a seed listed %d tables, want the 15 of the slice", len(f.Policy.Tables))
	}

	out := p.run(nil, "orders:48213")
	expect(t, out, cli.ExitOK, "using rowpull.json", "37 rows from 15 tables", "27 masked columns", "not anonymous", "depth limit 2",
		"kept columns were not searched for them", "wrote orders-48213.sql")
	if out.stdout != "" || strings.Contains(out.stderr, "leftover check") {
		t.Errorf("not short:\n%s%s", out.stdout, out.stderr)
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "orders-48213.sql"))
	if err != nil {
		t.Fatal(err)
	}
	name, db := load(t, string(data))
	if n := counts(t, db, name)["orders"]; n != 1 || strings.Contains(string(data), "asha@example.test") {
		t.Errorf("%d orders, or an original email", n)
	}
	if _, err := exec.LookPath("git"); err == nil {
		const tip = "add this line to .gitignore: /orders-*.sql"
		expect(t, out, cli.ExitOK, tip)
		if err := os.WriteFile(filepath.Join(p.dir, ".gitignore"), []byte("/orders-*.sql\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out := p.run(nil, "orders:48213"); strings.Contains(out.stderr, tip) {
			t.Error("the tip is still there after it was followed")
		}
	}
	expect(t, p.run(nil, "orders:48213", "--verbose"), cli.ExitOK, "leftover check: looked for", "row lookup queries")

	// A folder below the root finds the file, and a pipe gets the SQL.
	below := *p
	below.dir, below.piped = filepath.Join(p.dir, "app"), true
	if err := os.Mkdir(below.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out = below.run(nil, "orders:48213")
	expect(t, out, cli.ExitOK, "using ../rowpull.json")
	if !strings.Contains(out.stdout, "INSERT INTO") || below.has("orders-48213.sql") {
		t.Error("the pipe did not get the SQL")
	}
}

func TestInitExportsAtOnce(t *testing.T) {
	p := newProjectDir(t, source)
	// Starts from the daily command, without any setup.
	expect(t, p.run(answers("", "", "k", "k", "", "", "", ""), "orders:48213"), cli.ExitOK, "Set it up now?", "wrote orders-48213.sql")
	if !p.has("orders-48213.sql") {
		t.Error("no file")
	}
}

func TestInitAsksForTheFirstRecord(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answers("orders", "orders:48213", "", "k", "q"), "init"), cli.ExitOK, "bad seed", "Continue with 'rowpull init orders:48213'")
}

func TestInitSkipStillBlocks(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answers("", "s", "k", "", "", ""), "init", "orders:48213"), cli.ExitOK, "7 column name(s) are still undecided")
	if d := p.file().Policy.Tables["users"]["created_at"]; d.Action != mask.Review {
		t.Errorf("a skipped column is %q", d.Action)
	}
	expect(t, p.run(nil, "orders:48213"), cli.ExitFailure, "nothing was exported", "run 'rowpull init orders:48213'")
	if p.has("orders-48213.sql") {
		t.Error("a blocked export wrote a file")
	}
	// The same command on a terminal asks for the rest only, and goes on.
	in := answers("", "k")
	expect(t, p.run(in, "orders:48213"), cli.ExitOK, "7 column names without a decision", "[1 to 7 of 7] Times", "wrote orders-48213.sql")
	if in.turn != 2 {
		t.Errorf("asked %d questions, want 2", in.turn)
	}
}

func TestInitDeclined(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answers("n"), "orders:48213"), cli.ExitFailure, "nothing was exported")
	expect(t, p.run(answers("x", "q"), "orders:48213"), cli.ExitFailure, "or q to stop", "nothing was exported")
	expect(t, p.run(answers(), "orders:48213"), cli.ExitFailure, "nothing was exported")
	if p.has(config.Name) || p.has("orders-48213.sql") {
		t.Error("a file was written")
	}
}

func TestInitMaskBackAndOneByOne(t *testing.T) {
	p := newProjectDir(t, source)
	out := p.run(answers("", "b", "k", "b", "m", // Times: nothing to go back to, keep, back, mask.
		"o", "k", "m", "b", "k", // Types: carrier keep, event mask, back, event keep.
		"", "", "", "n"), "init", "orders:48213")
	expect(t, out, cli.ExitOK, "This is the first question", "[8 of 26]", "[9 of 26]", "saved rowpull.json")
	tables := p.file().Policy.Tables
	if d := tables["users"]["created_at"]; d.Action != mask.DateShift || d.MaxDays != mask.DefaultShiftDays {
		t.Errorf("created_at is %+v", d)
	}
	if a, b := tables["shipments"]["carrier"].Action, tables["order_events"]["event"].Action; a != mask.Keep || b != mask.Keep {
		t.Errorf("carrier %q, event %q", a, b)
	}
}

func TestInitQuitAndResume(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answers("", "k", "q"), "init", "orders:48213"), cli.ExitOK, "your answers are saved")
	// An edit by hand between two runs must survive as well.
	path := filepath.Join(p.dir, config.Name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), `"email": "email"`, `"email": "hash"`, 1)
	if edited == string(data) {
		t.Fatal("nothing to edit")
	}
	if err := os.WriteFile(path, []byte(edited), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	in := answers("m", "", "", "", "n")
	expect(t, p.run(in, "init", "orders:48213"), cli.ExitOK, "[1 to 2 of 19] Types", "saved rowpull.json")
	users := p.file().Policy.Tables["users"]
	if users["created_at"].Action != mask.Keep || users["email"].Action != mask.Hash {
		t.Errorf("an earlier decision was changed: %+v", users)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("the file mode changed: %v %v", info, err)
	}
}

func TestInitInterrupted(t *testing.T) {
	t.Run("Ctrl+C", func(t *testing.T) {
		p := newProjectDir(t, source)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		in := answers("", "k", "k")
		in.before = map[int]func(){2: func() {
			cancel()
			time.Sleep(20 * time.Millisecond)
		}}
		expect(t, p.runContext(ctx, in, "init", "orders:48213"), cli.ExitFailure, "your answers are saved")
		if d := p.file().Policy.Tables["users"]["created_at"]; d.Action != mask.Keep {
			t.Errorf("the answer before Ctrl+C is lost: %q", d.Action)
		}
		if d := p.file().Policy.Tables["shipments"]["carrier"]; d.Action != mask.Review {
			t.Errorf("the answer after Ctrl+C counted: %q", d.Action)
		}
	})
	t.Run("end of input", func(t *testing.T) {
		p := newProjectDir(t, source)
		expect(t, p.run(answers("", "k"), "init", "orders:48213"), cli.ExitOK, "your answers are saved")
		if d := p.file().Policy.Tables["users"]["created_at"]; d.Action != mask.Keep {
			t.Errorf("created_at is %q", d.Action)
		}
	})
	t.Run("changed meanwhile", func(t *testing.T) {
		p := newProjectDir(t, source)
		in := answers("", "k", "k")
		const theirs = `{"version": 1, "tables": {}}`
		in.before = map[int]func(){1: func() {
			if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(theirs), 0o644); err != nil {
				t.Error(err)
			}
		}}
		expect(t, p.run(in, "init", "orders:48213"), cli.ExitFailure, "changed by something else")
		if data, _ := os.ReadFile(filepath.Join(p.dir, config.Name)); string(data) != theirs {
			t.Error("the edit of somebody else was overwritten")
		}
	})
}

// Enter alone must never keep an uncertain column, and nonsense is no answer.
func TestInitGarbageAndDefaults(t *testing.T) {
	p := newProjectDir(t, source)
	in := answers("", "", "yes", "keep it", "\x1b[A", strings.Repeat("k", 500), "s", "s", "", "", "")
	expect(t, p.run(in, "init", "orders:48213"), cli.ExitOK, "no safe default", "type one of the letters", "still undecided")
	for table, columns := range p.file().Policy.Tables {
		for column, d := range columns {
			for _, uncertain := range []string{"created_at", "carrier", "sku", "city", "specs", "c_text"} {
				if column == uncertain && d.Action == mask.Keep {
					t.Errorf("%s.%s is kept without an answer", table, column)
				}
			}
		}
	}
}

func TestInitWithoutTerminal(t *testing.T) {
	p := newProjectDir(t, source)
	out := p.run(nil, "init", "orders:48213")
	expect(t, out, cli.ExitOK, "added: ", "review: created_at in users", "possible relation: comments(", "in a terminal to decide")
	if f := p.file(); len(f.Relations.Polymorphic) != 0 || f.Policy.Tables["users"]["created_at"].Action != mask.Review {
		t.Error("something uncertain was decided without a user")
	}
	expect(t, p.run(nil, "orders:48213"), cli.ExitFailure, "nothing was exported")
	all := newProjectDir(t, source)
	expect(t, all.run(nil, "init"), cli.ExitOK, "wrote rowpull.json")
	if n := len(all.file().Policy.Tables); n <= 15 {
		t.Errorf("init without a seed listed %d tables", n)
	}
}

func TestInitLinks(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answers("o", "n", "q"), "init", "orders:48213"), cli.ExitOK, "[1 of 1] comments(")
	if r := p.file().Relations; len(r.Ignore) != 1 || len(r.Polymorphic) != 0 {
		t.Errorf("relations: %+v", r)
	}
	other := newProjectDir(t, source)
	expect(t, other.run(answers("n", "q"), "init", "orders:48213"), cli.ExitOK)
	f := other.file()
	if _, ok := f.Policy.Tables["comments"]; ok || len(f.Relations.Polymorphic)+len(f.Relations.Ignore) != 0 {
		t.Error("a declined link was followed or stored")
	}
}

func TestProjectAndFlags(t *testing.T) {
	p := setUp(t)
	policyFile := examplePolicy(t)
	out := p.run(nil, "orders:48213", "--policy", policyFile, "--out", filepath.Join(p.dir, "a.sql"))
	expect(t, out, cli.ExitOK, "using only the relations of rowpull.json", "37 rows from 15 tables")
	out = p.run(nil, "orders:48213", "--relations", relationsFile(t))
	// audit_logs is only reachable with the relations file, and rowpull.json has no decision for it.
	expect(t, out, cli.ExitFailure, "using the policy of rowpull.json, and the relations of", "audit_logs")
	out = p.run(nil, "orders:48213", "--policy", policyFile, "--relations", relationsFile(t))
	expect(t, out, cli.ExitOK, "40 rows from 16 tables")
	if strings.Contains(out.stderr, "rowpull.json") {
		t.Errorf("names a file that it does not use:\n%s", out.stderr)
	}
	expect(t, p.run(nil, "orders:48213", "--unsafe-no-mask"), cli.ExitOK, "UNMASKED", "using only the relations")
	expect(t, p.run(nil, "policy", "check"), cli.ExitFailure, "rowpull.json has")

	path := filepath.Join(p.dir, config.Name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	named := strings.Replace(string(data), `"version": 1,`, `"version": 1, "source_env": "SHOP_DSN",`, 1)
	if err := os.WriteFile(path, []byte(named), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, p.run(nil, "orders:48213"), cli.ExitUsage, "export SHOP_DSN=")
	p.env["SHOP_DSN"] = readerDSN(source)
	expect(t, p.run(nil, "orders:48213"), cli.ExitOK)
	if err := os.WriteFile(path, []byte(strings.Replace(named, `"tables"`, `"tables": {}, "tables"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, p.run(nil, "orders:48213"), cli.ExitFailure, `duplicate key "tables"`)
}

func TestOutputFile(t *testing.T) {
	p := setUp(t)
	path := filepath.Join(p.dir, "orders-48213.sql")
	const precious = "-- my own notes\nSELECT 1;\n"
	if err := os.WriteFile(path, []byte(precious), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, p.run(nil, "orders:48213"), cli.ExitFailure, "was not written by rowpull")
	expect(t, p.run(nil, "orders:48213", "--out", path), cli.ExitFailure, "was not written by rowpull")
	if data, _ := os.ReadFile(path); string(data) != precious {
		t.Error("a foreign file was changed")
	}
	other := filepath.Join(p.dir, "other.sql")
	expect(t, p.run(nil, "orders:48213", "--out", other), cli.ExitOK)
	expect(t, p.run(nil, "orders:48213", "--out", other), cli.ExitOK) // Its own file is replaced.
	expect(t, p.run(nil, "order_items:order_id=48213,line_no=1", "--depth", "0"), cli.ExitOK, "wrote order_items-order_id-48213-line_no-1-")
	expect(t, p.run(nil, "coupons:WELCOME10", "--depth", "0"), cli.ExitOK, "wrote coupons-WELCOME10.sql")
}

// A key that the policy masks must not appear in the file name. Slashes and dots
// must not lead to another folder.
func TestOutputNameHidesMaskedKeys(t *testing.T) {
	name, db := newDatabase(t, `CREATE TABLE people (email VARCHAR(100) PRIMARY KEY); CREATE TABLE files (path VARCHAR(100) PRIMARY KEY)`)
	mustExec(t, db, "INSERT INTO people VALUES ('ravi@example.test'); INSERT INTO files VALUES ('../../etc/x')")
	p := newProjectDir(t, name)
	if err := os.WriteFile(filepath.Join(p.dir, config.Name),
		[]byte(`{"version": 1, "tables": {"people": {"email": "email"}, "files": {"path": "keep"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := p.run(nil, "people:ravi@example.test")
	expect(t, out, cli.ExitOK, "wrote people-slice.sql")
	if strings.Contains(out.stderr, "ravi") {
		t.Error("the output shows the masked key")
	}
	expect(t, p.run(nil, "files:../../etc/x"), cli.ExitOK, "wrote files-etc-x-", "UNMASKED")
}

// All gates of an export must hold on the new path, also for a kept column that
// holds a masked value.
func TestLeftoversOnTheNewPath(t *testing.T) {
	const ddl = `CREATE TABLE members (id INT PRIMARY KEY, email VARCHAR(100) NOT NULL, memo VARCHAR(200) NOT NULL)`
	database, db := newDatabase(t, ddl)
	mustExec(t, db, "INSERT INTO members VALUES (1, 'asha@example.test', 'wrote from asha@example.test')")
	start := func() *project {
		p := newProjectDir(t, database)
		expect(t, p.run(answers("k", "n"), "init", "members:1"), cli.ExitOK, "saved rowpull.json")
		expect(t, p.run(nil, "members:1"), cli.ExitFailure, "members.memo (keep): 1 row(s) with an original of members.email")
		if p.has("members-1.sql") {
			t.Fatal("a file with an original was written")
		}
		return p
	}
	p := start()
	expect(t, p.run(answers("q"), "members:1"), cli.ExitFailure, "nothing was exported")
	expect(t, p.run(answers(""), "members:1"), cli.ExitOK, "wrote members-1.sql") // Enter masks.
	if data, _ := os.ReadFile(filepath.Join(p.dir, "members-1.sql")); strings.Contains(string(data), "asha") || len(data) == 0 {
		t.Error("the original is still in the file")
	}
	p = start()
	expect(t, p.run(answers("a"), "members:1"), cli.ExitOK, "accepted by allow_leftovers", "wrote members-1.sql")
	if d := p.file().Policy.Tables["members"]["memo"]; !d.AllowLeftovers || d.Action != mask.Keep {
		t.Errorf("memo: %+v", d)
	}
}

func TestLoadLocal(t *testing.T) {
	p := setUp(t)
	name, db := newDatabase(t, fixture.Schema)
	local := dsn("root", "rowpull_throwaway", name)
	total := func() (n int) {
		for _, c := range counts(t, db, name) {
			n += c
		}
		return n
	}
	unchanged := func(want int, out output, code int, texts ...string) {
		t.Helper()
		expect(t, out, code, texts...)
		if n := total(); n != want {
			t.Fatalf("the local database has %d rows, want %d", n, want)
		}
	}
	unchanged(0, p.run(nil, "orders:48213", "--load", sameServer, "--yes"), cli.ExitUsage, "export ROWPULL_LOCAL_DSN=")
	for _, bad := range []struct{ dsn, want string }{
		{dsn("root", "rowpull_throwaway", source), "is the source database itself"},
		{strings.Replace(local, "127.0.0.1", "10.1.2.3", 1), "is not this machine"},
	} {
		p.env["ROWPULL_LOCAL_DSN"] = bad.dsn
		unchanged(0, p.run(nil, "orders:48213", "--load", sameServer, "--yes"), cli.ExitFailure, bad.want)
	}
	p.env["ROWPULL_LOCAL_DSN"] = local
	unchanged(0, p.run(nil, "orders:48213", "--load", sameServer), cli.ExitFailure, "needs --yes")
	unchanged(0, p.run(answers(""), "orders:48213", "--load", sameServer), cli.ExitFailure, "target: database "+name, "nothing was loaded") // Enter is no.
	unchanged(37, p.run(answers("y"), "orders:48213", "--load", sameServer), cli.ExitOK, ": 37 new, 0 replaced, 0 kept")
	assertNoOrphans(t, db)
	if p.has("orders-48213.sql") {
		t.Error("--load alone must not write a file")
	}

	mustExec(t, db, "UPDATE users SET name = 'Local' WHERE id = 501; SET foreign_key_checks = 0; DELETE FROM payments")
	left := total()
	unchanged(left, p.run(nil, "orders:48213", "--load", sameServer, "--yes"), cli.ExitFailure, "--existing skip", "users (")
	unchanged(left, p.run(answers("q"), "orders:48213", "--load", sameServer), cli.ExitFailure, "nothing was loaded")
	unchanged(37, p.run(nil, "orders:48213", "--load", sameServer, "--yes", "--existing", "skip"), cli.ExitOK, " replaced, ", " kept")
	if n := number(t, db, "SELECT COUNT(*) FROM users WHERE name = 'Local'"); n != 1 {
		t.Error("skip changed a local row")
	}
	unchanged(37, p.run(answers("r", "y"), "orders:48213", "--load", sameServer), cli.ExitOK, "0 new, ")
	if n := number(t, db, "SELECT COUNT(*) FROM users WHERE name = 'Local'"); n != 0 {
		t.Error("replace kept the local row")
	}
	assertNoOrphans(t, db)
}

// The flag for a source that is a MySQL on this machine, as it is in all tests.
const sameServer = "--allow-same-server"

// Without the flag, a target on the server of the source is refused, whatever its
// database is called. --yes must not stand in for it.
func TestLoadRefusesTheServerOfTheSource(t *testing.T) {
	p := setUp(t)
	name, db := newDatabase(t, fixture.Schema)
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
	for _, args := range [][]string{{"--yes"}, {}} {
		out := p.run(answers("y", "y"), append([]string{"orders:48213", "--load"}, args...)...)
		expect(t, out, cli.ExitFailure, "same MySQL server as the source", sameServer)
	}
	expect(t, p.run(nil, "orders:48213", "--load", "--yes"), cli.ExitFailure, "same MySQL server as the source")
	if got := counts(t, db, name); len(got) != 0 {
		t.Errorf("rows were loaded: %v", got)
	}
	expect(t, p.run(nil, "orders:48213", sameServer), cli.ExitUsage, "together with --load")
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", source)
	expect(t, p.run(nil, "orders:48213", "--load", "--yes", sameServer), cli.ExitFailure, "is the source database itself")
}

const codeSchema = `CREATE TABLE owners (id INT PRIMARY KEY, code VARCHAR(20) NOT NULL UNIQUE, name VARCHAR(50));
	CREATE TABLE pets (id INT PRIMARY KEY, owner_code VARCHAR(20) NOT NULL,
		CONSTRAINT pets_fk FOREIGN KEY (owner_code) REFERENCES owners (code) ON UPDATE CASCADE)`

// codeProject has owner 1 with code NEW and pet 1 in the source.
func codeProject(t *testing.T) *project {
	t.Helper()
	from, db := newDatabase(t, codeSchema)
	mustExec(t, db, "INSERT INTO owners VALUES (1, 'NEW', 'x'); INSERT INTO pets VALUES (1, 'NEW')")
	p := newProjectDir(t, from)
	if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(`{"version": 1, "tables": {
		"owners": {"id": "keep", "code": "keep", "name": "redact"}, "pets": {"id": "keep", "owner_code": "keep"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReplaceKeepsReferencesOfOtherRows(t *testing.T) {
	p := codeProject(t)
	for _, tt := range []struct {
		name, rows, existing string
		refused              bool
	}{
		{"another row uses the old value", "INSERT INTO owners VALUES (1, 'OLD', 'y'); INSERT INTO pets VALUES (7, 'OLD')", "replace", true},
		{"only a row of the slice uses it", "INSERT INTO owners VALUES (1, 'OLD', 'y'); INSERT INTO pets VALUES (1, 'OLD')", "replace", false},
		{"nobody uses it", "INSERT INTO owners VALUES (1, 'OLD', 'y')", "replace", false},
		{"the value stays", "INSERT INTO owners VALUES (1, 'new', 'y'); INSERT INTO pets VALUES (7, 'NEW')", "replace", false},
		{"a new row needs the value that skip leaves out", "INSERT INTO owners VALUES (1, 'OLD', 'y')", "skip", true},
		{"skip with the same value", "INSERT INTO owners VALUES (1, 'NEW', 'y')", "skip", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name, db := newDatabase(t, codeSchema)
			mustExec(t, db, tt.rows)
			p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
			before := strs(t, db, "SELECT CONCAT_WS('|', id, code, name) FROM owners")
			out := p.run(nil, "owners:1", "--load", "--yes", sameServer, "--existing", tt.existing)
			if tt.refused {
				expect(t, out, cli.ExitFailure, "nothing was loaded", "pets(owner_code)", "owners(code)")
				if after := strs(t, db, "SELECT CONCAT_WS('|', id, code, name) FROM owners"); strings.Join(after, ";") != strings.Join(before, ";") {
					t.Errorf("owners changed from %v to %v", before, after)
				}
			} else {
				expect(t, out, cli.ExitOK, "loaded into")
			}
			assertNoOrphans(t, db)
		})
	}
}

// The same for a relation that only the relations file declares, and with more
// rows than fit into one query.
func TestReplaceChecksDeclaredRelationsInBatches(t *testing.T) {
	const ddl = `CREATE TABLE owners (id INT PRIMARY KEY, code VARCHAR(20) NOT NULL); CREATE TABLE pets (id INT PRIMARY KEY, owner_code VARCHAR(20) NOT NULL)`
	const pets = "INSERT INTO pets WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < 250) SELECT i, '%s' FROM n"
	from, db := newDatabase(t, ddl)
	mustExec(t, db, "INSERT INTO owners VALUES (1, 'NEW'); "+fmt.Sprintf(pets, "NEW"))
	p := newProjectDir(t, from)
	rel := writeFile(t, "r.json", []byte(`{"foreign_keys": [{"table": "pets", "columns": ["owner_code"], "references": {"table": "owners", "columns": ["code"]}}]}`))
	name, local := newDatabase(t, ddl)
	mustExec(t, local, "INSERT INTO owners VALUES (1, 'OLD'); "+fmt.Sprintf(pets, "OLD"))
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
	args := []string{"owners:1", "--unsafe-no-mask", "--relations", rel, "--max-children", "1000", "--load", "--yes", sameServer, "--existing", "replace"}
	expect(t, p.run(nil, args...), cli.ExitOK, "0 new, 251 replaced, 0 kept")
	mustExec(t, local, "UPDATE owners SET code = 'OLD'; UPDATE pets SET owner_code = 'OLD'; INSERT INTO pets VALUES (900, 'OLD')")
	expect(t, p.run(nil, args...), cli.ExitFailure, "nothing was loaded", "but 1 other local row(s) in pets(owner_code)")
	if n := number(t, local, "SELECT COUNT(*) FROM pets WHERE owner_code = 'OLD'"); n != 251 {
		t.Errorf("%d rows keep the old value, want 251", n)
	}
}

// A trigger can write to a table without transactions, and that stays.
func TestLoadFailureIsHonestAboutTriggers(t *testing.T) {
	p := setUp(t)
	name, db := newDatabase(t, fixture.Schema)
	mustExec(t, db, "CREATE TABLE trail (n INT) ENGINE=MyISAM; "+
		"CREATE TRIGGER trail_it AFTER INSERT ON addresses FOR EACH ROW INSERT INTO trail VALUES (1); "+
		"ALTER TABLE users ADD CONSTRAINT never CHECK (CHAR_LENGTH(name) < 0)")
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
	out := p.run(nil, "orders:48213", "--load", "--yes", sameServer)
	expect(t, out, cli.ExitFailure, "MySQL error 3819", "rolled back", "triggers on addresses")
	if strings.Contains(out.stderr, "unchanged") {
		t.Errorf("claims that nothing changed:\n%s", out.stderr)
	}
	if n := number(t, db, "SELECT COUNT(*) FROM trail"); n == 0 {
		t.Fatal("the trigger left nothing, so this test proves nothing")
	}
}

// The connection breaks right after COMMIT was sent. The rows are there, and
// rowpull cannot know it.
func TestLoadCommitUnknown(t *testing.T) {
	p := setUp(t)
	name, db := newDatabase(t, fixture.Schema)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", address)
			if err != nil {
				_ = client.Close()
				return
			}
			go func() { _, _ = io.Copy(client, server) }()
			go func() {
				buf := make([]byte, 1<<16)
				for {
					n, err := client.Read(buf)
					if bytes.Contains(buf[:n], []byte("COMMIT")) {
						_ = client.Close()
						_, _ = server.Write(buf[:n])
						time.Sleep(200 * time.Millisecond)
						_ = server.Close()
						return
					}
					if n > 0 {
						_, _ = server.Write(buf[:n])
					}
					if err != nil {
						_ = server.Close()
						return
					}
				}
			}()
		}
	}()
	p.env["ROWPULL_LOCAL_DSN"] = strings.Replace(dsn("root", "rowpull_throwaway", name), address, listener.Addr().String(), 1)
	out := p.run(nil, "orders:48213", "--load", "--yes", sameServer)
	expect(t, out, cli.ExitFailure, "not known whether")
	for _, wrong := range []string{"unchanged", "nothing was loaded", "rolled back"} {
		if strings.Contains(out.stderr, wrong) {
			t.Errorf("claims %q:\n%s", wrong, out.stderr)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if len(counts(t, db, name)) == 0 {
		t.Fatal("the commit did not arrive, so this test proves nothing")
	}
}

func TestUnmaskedSummary(t *testing.T) {
	p := newProjectDir(t, source)
	out := p.run(nil, "orders:48213", "--unsafe-no-mask")
	expect(t, out, cli.ExitOK, "nothing is masked", "UNMASKED", "wrote orders-48213.sql")
	if strings.Contains(out.stderr, "masked column") {
		t.Errorf("counts masked columns:\n%s", out.stderr)
	}
}

// What the question announces must be what happens, also for a table without a key.
func TestLoadCounts(t *testing.T) {
	const ddl = `CREATE TABLE boxes (id INT PRIMARY KEY, label VARCHAR(20)); CREATE TABLE marks (box_id INT, tag VARCHAR(20),
		CONSTRAINT marks_fk FOREIGN KEY (box_id) REFERENCES boxes (id))`
	from, db := newDatabase(t, ddl)
	mustExec(t, db, "INSERT INTO boxes VALUES (1, 'one'); INSERT INTO marks VALUES (1, 'a'), (1, 'b'), (1, 'c')")
	p := newProjectDir(t, from)
	for existing, want := range map[string]string{"skip": "2 new, 0 replaced, 2 kept", "replace": "2 new, 1 replaced, 1 kept"} {
		name, local := newDatabase(t, ddl)
		mustExec(t, local, "INSERT INTO boxes VALUES (1, 'mine'); INSERT INTO marks VALUES (1, 'a')")
		p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
		out := p.run(answers("y"), "boxes:1", "--unsafe-no-mask", "--load", sameServer, "--existing", existing)
		expect(t, out, cli.ExitOK, "Load into "+name+": "+want+"?", "loaded into "+name+": "+want)
		label := map[string]string{"skip": "mine", "replace": "one"}[existing]
		if got := strs(t, local, "SELECT label FROM boxes"); len(got) != 1 || got[0] != label || number(t, local, "SELECT COUNT(*) FROM marks") != 3 {
			t.Errorf("%s: boxes %v", existing, got)
		}
	}
}

func TestLoadFailureChangesNothing(t *testing.T) {
	p := setUp(t)
	for _, tt := range []struct{ name, change, want, outcome string }{
		{"refused by a constraint", "ALTER TABLE users ADD CONSTRAINT never CHECK (CHAR_LENGTH(name) < 0)", "MySQL error 3819", "rolled back"},
		{"missing table", "SET foreign_key_checks = 0; DROP TABLE refunds", "has no refunds. Run your migrations first", "nothing was loaded"},
		{"missing column", "ALTER TABLE users DROP COLUMN phone", "has no users.phone", "nothing was loaded"},
		{"no transactions", "SET foreign_key_checks = 0; DROP TABLE order_events; CREATE TABLE order_events (order_id INT) ENGINE=MyISAM", "uses MyISAM", "nothing was loaded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name, db := newDatabase(t, fixture.Schema)
			mustExec(t, db, tt.change)
			p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
			expect(t, p.run(nil, "orders:48213", "--load", sameServer, "--yes"), cli.ExitFailure, tt.want, tt.outcome)
			if got := counts(t, db, name); len(got) != 0 {
				t.Errorf("rows were left: %v", got)
			}
		})
	}
}
