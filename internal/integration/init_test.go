package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// Keys as a terminal sends them.
const (
	enter = "\r"
	down  = "\x1b[B"
	esc   = "\x1b"
	space = " "
)

// question is the text of the one question before an export.
const question = "How do you want to continue?"

// useDatabase starts the question before rowpull.json is created.
const useDatabase = "Use database \""

// isRight is the question after the list, before anything is saved.
const isRight = "Is this right?"

// openList opens the list for the order of the shop.
var openList = step{text: question, keys: down + down + down + enter}

// step waits for a text on the screen, and then presses keys.
type step struct {
	text, keys string
	before     func() // Runs ahead of the keys, for what happens meanwhile.
}

// user sits in front of the terminal. Input ends after the last step.
type user struct {
	steps []step
	used  int
	seen  int
	rest  string // Keys that did not fit into one read.
	out   *screenBuffer
}

func press(steps ...step) *user { return &user{steps: steps} }

// answer presses keys at the question before an export.
func answer(keys string) *user { return press(step{text: question, keys: keys}) }

func (u *user) Read(p []byte) (int, error) {
	if u.rest != "" {
		n := copy(p, u.rest)
		u.rest = u.rest[n:]
		return n, nil
	}
	if u.used >= len(u.steps) {
		return 0, io.EOF
	}
	s := u.steps[u.used]
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		text := u.out.String()
		if i := strings.Index(text[u.seen:], s.text); i >= 0 {
			u.seen = len(text)
			break
		}
		if u.out.closed.Load() || time.Now().After(deadline) {
			return 0, io.EOF
		}
	}
	if s.before != nil {
		s.before()
	}
	u.used++
	n := copy(p, s.keys)
	u.rest = s.keys[n:]
	return n, nil
}

// screenBuffer is written and read at the same time.
type screenBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed atomic.Bool
}

func (b *screenBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *screenBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type project struct {
	t        *testing.T
	dir      string
	database string
	env      map[string]string
	piped    bool // Stdout is not a screen.
	dumb     bool // The terminal cannot move the cursor.
	asks     bool // The test itself answers which database a new file is for.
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

// run executes the command. A nil user means that there is no terminal.
func (p *project) run(in *user, args ...string) output {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return p.runContext(ctx, in, args...)
}

func (p *project) runContext(ctx context.Context, in *user, args ...string) output {
	p.t.Helper()
	var stdout bytes.Buffer
	var stderr screenBuffer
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
		if p.asksDatabase(args) {
			first := step{text: useDatabase, keys: enter}
			if p.dumb {
				first = step{text: "Type a number", keys: "\n"}
			}
			in.steps = append([]step{first}, in.steps...)
		}
		in.out = &stderr
		defer stderr.closed.Store(true)
		env.UI = ui.New(ui.Config{In: in, Out: &stderr, Unicode: true, Dumb: p.dumb})
	}
	code := cli.RunEnv(ctx, args, env)
	out := output{code, stdout.String(), stderr.String()}
	for _, problem := range badStyles(out.stderr) {
		p.t.Error(problem)
	}
	for _, secret := range []string{"throwaway", "asha@example.test", "Asha Example", "+1 555 0100 501"} {
		if strings.Contains(out.stdout+out.stderr, secret) {
			p.t.Errorf("%v shows %q:\n%s%s", args, secret, out.stdout, out.stderr)
		}
	}
	return out
}

// asksDatabase reports whether a command will create rowpull.json, and the test is not
// about the question that comes first then.
func (p *project) asksDatabase(args []string) bool {
	p.t.Helper()
	_, found, err := config.Find(p.dir)
	if err != nil {
		p.t.Fatal(err)
	}
	return !p.asks && !found && !slices.ContainsFunc(args, func(a string) bool {
		return slices.Contains([]string{"policy", "relations", "--policy", "--unsafe-no-mask", "--dry-run"}, a)
	})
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

// setUp decides once and keeps settings and real dates.
func setUp(t *testing.T) *project {
	t.Helper()
	p := newProjectDir(t, source)
	expect(t, p.run(answer(down+down+enter), "init", "orders:48213"), cli.ExitOK, "SAVED", "rowpull orders:48213")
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

// undecided lists the columns of the file that still wait, and those that are kept
// although Enter alone was pressed and only a person can say that they are harmless.
func undecided(f *config.File) (out []string) {
	uncertain := []string{"created_at", "placed_at", "happened_at", "carrier", "event", "sku", "city", "specs", "body", "date_of_birth", "c_text"}
	for table, columns := range f.Policy.Tables {
		for column, d := range columns {
			if d.Action == mask.Review || d.Action == mask.Keep && slices.Contains(uncertain, column) {
				out = append(out, table+"."+column)
			}
		}
	}
	for column, d := range f.Policy.Columns {
		if d.Action != mask.Redact && d.Action != mask.Hash && d.Action != mask.DateShift {
			out = append(out, "rule "+column)
		}
	}
	return out
}

func TestOneEnterExportsMasked(t *testing.T) {
	p := newProjectDir(t, source)
	in := answer(enter)
	out := p.run(in, "orders:48213")
	expect(t, out, cli.ExitOK, "Found 37 linked rows in 15 tables", "also follows 1 link", "DONE", "orders-48213.sql", "Hidden is not anonymous", "saved in rowpull.json")
	if open := undecided(p.file()); len(open) > 0 {
		t.Errorf("undecided or kept: %v", open)
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "orders-48213.sql"))
	if err != nil {
		t.Fatal(err)
	}
	// What was shown is what is in the file.
	shown := regexp.MustCompile(`users\.(?:name|email) +→  (.+?)[\r\n]`).FindAllStringSubmatch(out.stderr, -1)
	if len(shown) < 2 {
		t.Fatalf("no examples:\n%s", out.stderr)
	}
	for _, m := range shown {
		if !strings.Contains(string(data), "'"+m[1]+"'") {
			t.Errorf("the file does not hold the shown %q", m[1])
		}
	}
	name, db := load(t, string(data))
	if n := counts(t, db, name)["orders"]; n != 1 {
		t.Errorf("%d orders", n)
	}
	// The second run asks nothing.
	out = p.run(answer(enter), "orders:48213")
	expect(t, out, cli.ExitOK, "DONE")
	if strings.Contains(out.stderr, question) || strings.Contains(out.stderr, "\x1b") {
		t.Errorf("the second run asks:\n%s", out.stderr)
	}
}

func TestKeepDates(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answer(down+down+enter), "orders:48213"), cli.ExitOK, "DONE")
	users := p.file().Policy.Tables["users"]
	if users["created_at"].Action != mask.Keep || !users["date_of_birth"].Masks() || !users["email"].Masks() {
		t.Errorf("users: %+v", users)
	}
	for table, columns := range p.file().Policy.Tables {
		for column, d := range columns {
			if d.Action == mask.Review {
				t.Errorf("%s.%s is undecided", table, column)
			}
		}
	}
}

func TestChooseColumns(t *testing.T) {
	const list = "Tick what may be copied"
	p := newProjectDir(t, source)
	// Back from the list, and then again. The phone needs a y.
	in := press(openList, step{text: list, keys: esc}, step{text: question, keys: enter},
		step{text: list, keys: "carrier" + space}, step{text: "[ ] carrier", keys: esc},
		step{text: "[ ] App data", keys: "created_at" + space}, step{text: "[x] created_at", keys: esc},
		step{text: "[-] Check these", keys: "phone" + space}, step{text: "Copy its real values?", keys: "n"},
		step{text: "[ ] phone", keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "orders:48213"), cli.ExitOK, "DONE")
	tables := p.file().Policy.Tables
	if !tables["users"]["phone"].Masks() || !tables["shipments"]["carrier"].Masks() || tables["users"]["created_at"].Action != mask.Keep {
		t.Errorf("users %+v, shipments %+v", tables["users"], tables["shipments"])
	}
	p = newProjectDir(t, source)
	in = press(openList, step{text: list, keys: "last_ip" + space}, step{text: "Copy its real values?", keys: "y"}, step{text: "[x] last_ip", keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "orders:48213"), cli.ExitOK, "DONE")
	if d := p.file().Policy.Tables["users"]["last_ip"]; d.Action != mask.Keep {
		t.Errorf("last_ip: %+v", d)
	}
}

// Exports without a decision stay blocked where nobody can answer. On a terminal
// the same command asks and goes on.
func TestOpenDecisionsStillBlock(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(nil, "init", "orders:48213"), cli.ExitOK, "are undecided")
	expect(t, p.run(nil, "orders:48213"), cli.ExitFailure, "nothing was exported", "run 'rowpull orders:48213'")
	if p.has("orders-48213.sql") {
		t.Error("a blocked export wrote a file")
	}
	// An edit by hand and the mode of the file must survive.
	path := filepath.Join(p.dir, config.Name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), `"email": "email"`, `"email": "hash"`, 1)
	if edited == string(data) {
		t.Fatal("nothing to edit")
	}
	if err := errors.Join(os.WriteFile(path, []byte(edited), 0o640), os.Chmod(path, 0o640)); err != nil {
		t.Fatal(err)
	}
	expect(t, p.run(answer(enter), "orders:48213"), cli.ExitOK, "New columns that nobody has decided about", "DONE")
	if d := p.file().Policy.Tables["users"]["email"]; d.Action != mask.Hash {
		t.Errorf("an earlier decision was changed: %+v", d)
	}
	if open := undecided(p.file()); len(open) > 0 {
		t.Errorf("undecided or kept: %v", open)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("the file mode changed: %v %v", info, err)
	}
}

func TestCancelWritesNothing(t *testing.T) {
	for name, in := range map[string]*user{
		"Esc":          answer(esc),
		"Cancel":       answer(down + down + down + down + enter),
		"Ctrl+C":       answer("\x03"),
		"Ctrl+D":       answer("\x04"),
		"end of input": answer(""),
		"nobody there": press(),
		"in the list":  press(openList, step{text: "Tick what", keys: space + "\x03"}),
		"Ctrl+C after": press(openList, step{text: "Tick what", keys: enter}, step{text: isRight, keys: "\x03"}),
		"Cancel after": press(openList, step{text: "Tick what", keys: enter}, step{text: isRight, keys: down + down + enter}),
		"end after":    press(openList, step{text: "Tick what", keys: enter}, step{text: isRight}),
	} {
		t.Run(name, func(t *testing.T) {
			p := newProjectDir(t, source)
			expect(t, p.run(in, "orders:48213"), cli.ExitFailure, "Cancelled.")
			if p.has(config.Name) || p.has("orders-48213.sql") {
				t.Error("a file was written")
			}
		})
	}
	t.Run("signal", func(t *testing.T) {
		p := newProjectDir(t, source)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		in := press(step{text: question, keys: enter, before: func() {
			cancel()
			time.Sleep(20 * time.Millisecond)
		}})
		expect(t, p.runContext(ctx, in, "orders:48213"), cli.ExitFailure, "Cancelled.")
		if p.has(config.Name) || p.has("orders-48213.sql") {
			t.Error("the answer after the signal counted")
		}
	})
}

func TestFileChangedMeanwhile(t *testing.T) {
	p := newProjectDir(t, source)
	const theirs = `{"version": 1, "tables": {}}`
	in := press(step{text: question, keys: enter, before: func() {
		if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(theirs), 0o644); err != nil {
			t.Error(err)
		}
	}})
	expect(t, p.run(in, "orders:48213"), cli.ExitFailure, "changed by something else")
	if data, _ := os.ReadFile(filepath.Join(p.dir, config.Name)); string(data) != theirs {
		t.Error("the edit of somebody else was overwritten")
	}
}

// Nonsense before Enter must not lead to a column that is kept.
func TestGarbageKeys(t *testing.T) {
	p := newProjectDir(t, source)
	expect(t, p.run(answer("yes\x1b[Z\x1b[99;5u\x00\xff\xfe"+strings.Repeat("x", 500)+enter), "orders:48213"), cli.ExitOK, "DONE")
	if open := undecided(p.file()); len(open) > 0 {
		t.Errorf("undecided or kept: %v", open)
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

func TestInitOnATerminal(t *testing.T) {
	p := setUp(t)
	if p.has("orders-48213.sql") {
		t.Error("init exported something")
	}
	expect(t, p.run(press(step{text: "Your decisions so far", keys: enter}), "init", "orders:48213"), cli.ExitOK, "SAVED", "0 decisions changed")
	all := newProjectDir(t, source)
	expect(t, all.run(answer(enter), "init"), cli.ExitOK, "all tables", "SAVED")
	f := all.file()
	if open := undecided(f); len(open) > 0 || len(f.Policy.Tables) <= 15 {
		t.Errorf("%d tables, undecided or kept: %v", len(f.Policy.Tables), open)
	}
}

// A guessed link is followed only after the answer, and no is remembered.
func TestLinksNeedAnAnswer(t *testing.T) {
	p := newProjectDir(t, source)
	in := press(openList, step{text: "Tick what", keys: "commentable" + space}, step{text: "[ ] comments(", keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "orders:48213"), cli.ExitOK, "DONE")
	f := p.file()
	if len(f.Relations.Ignore) != 1 || len(f.Relations.Polymorphic) != 0 {
		t.Errorf("relations: %+v", f.Relations)
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "orders-48213.sql"))
	if err != nil || strings.Contains(string(data), "INSERT INTO `comments`") {
		t.Errorf("the skipped link was followed: %v", err)
	}
	details := press(step{text: question, keys: "d"}, step{text: "Links that MySQL does not know", keys: esc}, step{text: question, keys: esc})
	expect(t, newProjectDir(t, source).run(details, "orders:48213"), cli.ExitFailure, "comments(commentable_id", "Cancelled.")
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
		keep := press(step{text: question, keys: down + enter}, step{text: "[ ] memo", keys: "memo" + space}, step{text: "Copy its real values?", keys: "y"}, step{text: "[x] memo", keys: enter},
			step{text: isRight, keys: enter})
		expect(t, p.run(keep, "init", "members:1"), cli.ExitOK, "SAVED")
		expect(t, p.run(nil, "members:1"), cli.ExitFailure, "members.memo (keep): 1 row(s) with an original of members.email")
		if p.has("members-1.sql") {
			t.Fatal("a file with an original was written")
		}
		return p
	}
	p := start()
	const ask = "What should happen with this column?"
	expect(t, p.run(press(step{text: ask, keys: esc}), "members:1"), cli.ExitFailure, "members.memo shows a value of members.email in 1 row", "No data was exported")
	expect(t, p.run(press(step{text: ask, keys: enter}), "members:1"), cli.ExitOK, "DONE", "members-1.sql") // Enter masks.
	if data, _ := os.ReadFile(filepath.Join(p.dir, "members-1.sql")); strings.Contains(string(data), "asha") || len(data) == 0 {
		t.Error("the original is still in the file")
	}
	p = start()
	expect(t, p.run(press(step{text: ask, keys: down + enter}), "members:1"), cli.ExitOK, "members.memo still shows values that are hidden in members.email", "DONE")
	if d := p.file().Policy.Tables["members"]["memo"]; !d.AllowLeftovers || d.Action != mask.Keep {
		t.Errorf("memo: %+v", d)
	}
}

// write is the question before a load.
const write = "Write into "

func TestLoadLocal(t *testing.T) {
	p := setUp(t)
	// Rows of a table without a key are only recognised if their masks stay the same.
	p.env[mask.KeyVariable] = strings.Repeat("k", 32)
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
	unchanged(0, p.run(press(step{text: write, keys: enter}), "orders:48213", "--load", sameServer), cli.ExitFailure, name, address, "Nothing was loaded") // Enter is no.
	unchanged(37, p.run(press(step{text: write, keys: down + enter}), "orders:48213", "--load", sameServer), cli.ExitOK, "LOADED", "   37 new, 0 replaced, 0 kept",
		"See it:  database "+name+" at "+address, "select * from `orders` where `id` = 48213;")
	assertNoOrphans(t, db)
	if p.has("orders-48213.sql") {
		t.Error("--load alone must not write a file")
	}

	mustExec(t, db, "UPDATE users SET name = 'Local' WHERE id = 501; SET foreign_key_checks = 0; DELETE FROM payments")
	left := total()
	unchanged(left, p.run(nil, "orders:48213", "--load", sameServer, "--yes"), cli.ExitFailure, "--existing skip", "users (")
	unchanged(left, p.run(press(step{text: write, keys: enter}), "orders:48213", "--load", sameServer), cli.ExitFailure, "Nothing was loaded")
	unchanged(37, p.run(nil, "orders:48213", "--load", sameServer, "--yes", "--existing", "skip"), cli.ExitOK, " replaced, ", " kept")
	if n := number(t, db, "SELECT COUNT(*) FROM users WHERE name = 'Local'"); n != 1 {
		t.Error("skip changed a local row")
	}
	unchanged(37, p.run(press(step{text: write, keys: down + down + enter}), "orders:48213", "--load", sameServer), cli.ExitOK, "LOADED", "0 new, ")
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
		out := p.run(press(step{keys: down + enter}, step{keys: enter}), append([]string{"orders:48213", "--load"}, args...)...)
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
		out := p.run(press(step{text: write, keys: down + enter}), "boxes:1", "--unsafe-no-mask", "--load", sameServer, "--existing", existing)
		expect(t, out, cli.ExitOK, want+". ", "LOADED   "+name+"   "+want)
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
