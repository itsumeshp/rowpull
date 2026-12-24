package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// members is a table that two projects have, with another meaning of nickname.
const members = `CREATE TABLE members (id INT PRIMARY KEY, email VARCHAR(100) NOT NULL, nickname VARCHAR(50) NOT NULL);
INSERT INTO members VALUES (7311, 'asha@example.test', 'Quimby')`

const (
	anyway      = "--allow-other-database"
	whatToDo    = "What do you want to do?"
	oldFile     = `{"version": 1, "tables": {"members": {"id": "keep", "email": "email", "nickname": ` + shownKeep + `}}}`
	membersSeed = "members:7311"
)

// twoProjects returns a folder that is set up for its own database, and the name of
// another database with the same table. The terminal leads to the other one.
func twoProjects(t *testing.T) (p *project, other string) {
	t.Helper()
	needMySQL(t)
	own, _ := newDatabase(t, members)
	other, _ = newDatabase(t, members)
	p = newProjectDir(t, own)
	p.put(strings.Replace(oldFile, `"version": 1,`, `"version": 1, "databases": ["`+own+`"],`, 1))
	p.database = other
	return p, other
}

func (p *project) put(text string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) text() string {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, config.Name))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(data)
}

func (p *project) wantDatabases(want ...string) {
	p.t.Helper()
	if got := p.file().Databases; !slices.Equal(got, want) {
		p.t.Errorf("the file is for %q, want %q", got, want)
	}
}

func TestNewFileAsksForTheDatabase(t *testing.T) {
	database, _ := newDatabase(t, members)
	use := `Use database "` + database + `" for this project?`
	for _, args := range [][]string{{membersSeed}, {"init", membersSeed}, {"init"}, {"members"}} {
		for name, keys := range map[string]string{"Cancel": down + enter, "Esc": esc, "Ctrl+C": "\x03", "end of input": ""} {
			p := newProjectDir(t, database)
			p.asks = true
			out := p.run(press(step{text: use, keys: keys}), args...)
			expect(t, out, cli.ExitFailure, "Cancelled.", filepath.Join(filepath.Base(p.dir), config.Name))
			for _, early := range []string{question, "7311,", "❯ 7311", "Found "} {
				if strings.Contains(out.stderr, early) {
					t.Errorf("%v, %s: %q came before the answer:\n%s", args, name, early, out.stderr)
				}
			}
			if p.has(config.Name) || p.has("members-7311.sql") {
				t.Errorf("%v, %s: a file was written", args, name)
			}
		}
	}
	p := newProjectDir(t, database)
	p.asks = true
	// Yes alone saves nothing. The name comes with the answers.
	expect(t, p.run(press(step{text: use, keys: enter}, step{text: question, keys: esc}), membersSeed), cli.ExitFailure, "Cancelled.")
	if p.has(config.Name) {
		t.Error("the file was written before the last answer")
	}
	expect(t, p.run(press(step{text: use, keys: enter}, step{text: question, keys: enter}), membersSeed), cli.ExitOK, "DONE")
	p.wantDatabases(database)
	out := p.run(press(), membersSeed)
	expect(t, out, cli.ExitOK, "DONE")
	if strings.Contains(out.stderr, use) || strings.Contains(out.stderr, "No database name") {
		t.Errorf("the second run asks:\n%s", out.stderr)
	}
	// The flag is about another database, so a new file still gets its name.
	p = newProjectDir(t, database)
	p.asks = true
	expect(t, p.run(press(step{text: use, keys: enter}, step{text: question, keys: enter}), membersSeed, anyway), cli.ExitOK, "DONE")
	p.wantDatabases(database)
}

func TestOtherDatabaseOnATerminal(t *testing.T) {
	p, other := twoProjects(t)
	own, before := p.file().Databases[0], p.text()
	for name, keys := range map[string]string{"Enter": enter, "Esc": esc, "Ctrl+C": "\x03", "end of input": ""} {
		out := p.run(press(step{text: whatToDo, keys: keys}), membersSeed)
		expect(t, out, cli.ExitFailure, "Cancelled.", "OTHER DATABASE", own, other, filepath.Join(p.dir, config.Name),
			"ROWPULL_DSN='user:password@tcp(host:3306)/"+own+"'", "source_env")
		if p.has("members-7311.sql") || p.text() != before {
			t.Errorf("%s: something was written", name)
		}
	}
	expect(t, p.run(press(step{text: whatToDo, keys: down + enter}), membersSeed), cli.ExitOK, "DONE")
	if p.text() != before {
		t.Error("this once was saved")
	}
	out := p.run(press(step{text: whatToDo, keys: down + down + enter}), membersSeed)
	expect(t, out, cli.ExitOK, "DONE", `Database "`+other+`" saved in rowpull.json`)
	p.wantDatabases(own, other)
	if out := p.run(press(), membersSeed); out.code != cli.ExitOK || strings.Contains(out.stderr, whatToDo) {
		t.Errorf("it asks again:\n%s", out.stderr)
	}
	expect(t, p.run(nil, membersSeed), cli.ExitOK, "wrote")
}

// Decisions that are saved in the same run must not bring the name along.
func TestThisOnceWithNewDecisions(t *testing.T) {
	for name, tt := range map[string]struct {
		keys string
		args []string
	}{"answer": {down + enter, nil}, "flag": {"", []string{anyway}}} {
		p, _ := twoProjects(t)
		own := p.file().Databases[0]
		p.put(strings.Replace(p.text(), `, "nickname": `+shownKeep, "", 1))
		steps := []step{{text: question, keys: enter}}
		if tt.keys != "" {
			steps = append([]step{{text: whatToDo, keys: tt.keys}}, steps...)
		}
		out := p.run(press(steps...), append([]string{membersSeed}, tt.args...)...)
		expect(t, out, cli.ExitOK, "DONE")
		if !p.file().Policy.Tables["members"]["nickname"].Masks() {
			t.Errorf("%s: the decision is not saved", name)
		}
		p.wantDatabases(own)
	}
}

// Always is saved at once, so a later cancel does not lose it.
func TestAlwaysSurvivesACancel(t *testing.T) {
	p, other := twoProjects(t)
	own := p.file().Databases[0]
	p.put(strings.Replace(p.text(), `, "nickname": `+shownKeep, "", 1))
	in := press(step{text: whatToDo, keys: down + down + enter}, step{text: question, keys: esc})
	expect(t, p.run(in, membersSeed), cli.ExitFailure, "saved in rowpull.json", "Cancelled.")
	p.wantDatabases(own, other)
	// If it cannot be saved, nothing goes on.
	p, _ = twoProjects(t)
	in = press(step{text: whatToDo, keys: down + down + enter, before: func() { p.put(oldFile) }})
	expect(t, p.run(in, membersSeed), cli.ExitFailure, "changed by something else")
	if p.has("members-7311.sql") {
		t.Error("the export went on")
	}
}

// The case that this check is for: two folders, one terminal, the same table name.
func TestSameTableInTwoProjects(t *testing.T) {
	first, other := twoProjects(t)
	second := newProjectDir(t, other)
	expect(t, second.run(answer(enter), membersSeed), cli.ExitOK, "DONE")
	second.wantDatabases(other)
	if second.actions("members")["nickname"] == mask.Keep {
		t.Fatal("both projects decide the same, so this test proves nothing")
	}
	second.database, first.database = first.file().Databases[0], first.file().Databases[0]
	expect(t, first.run(nil, membersSeed), cli.ExitOK, "wrote")
	expect(t, second.run(nil, membersSeed), cli.ExitFailure, "rowpull.json is for database")
	expect(t, second.run(press(step{text: whatToDo, keys: enter}), membersSeed), cli.ExitFailure, "Cancelled.")
}

func TestOtherDatabaseWithoutATerminal(t *testing.T) {
	p, other := twoProjects(t)
	own, before := p.file().Databases[0], p.text()
	want := `error: rowpull.json is for database "` + own + `", but ROWPULL_DSN leads to "` + other + `"`
	pol, rel := writeFile(t, "p.json", []byte(oldFile)), writeFile(t, "r.json", []byte(`{}`))
	all := [][]string{
		{membersSeed}, {membersSeed, "--dry-run"}, {membersSeed, "--unsafe-no-mask"}, {membersSeed, "--policy", pol}, {membersSeed, "--relations", rel},
		{"init", membersSeed}, {"init"}, {"policy", "check"}, {"policy", "check", "--policy", pol}, {"policy", "check", "--relations", rel},
		{"policy", "init", "--policy", pol}, {"relations", "suggest"},
	}
	for _, args := range all {
		out := p.run(nil, args...)
		expect(t, out, cli.ExitFailure, want, anyway)
		if out.stdout != "" || strings.Count(strings.TrimSpace(out.stderr), "\n") != 0 || p.has("members-7311.sql") || p.text() != before {
			t.Errorf("%v: more than one line, or something was written:\n%s%s", args, out.stdout, out.stderr)
		}
	}
	for _, args := range all {
		if args[0] == "init" {
			continue // It would add tables to the file. See below.
		}
		expect(t, p.run(nil, append(slices.Clone(args), anyway)...), cli.ExitOK, "is used this once")
		if p.text() != before {
			t.Errorf("%v: the file changed", args)
		}
	}
	expect(t, p.run(nil, "init", anyway), cli.ExitOK, "wrote rowpull.json")
	p.wantDatabases(own)
	// Nothing of the file is used.
	for _, args := range [][]string{{membersSeed, "--policy", pol, "--relations", rel}, {membersSeed, "--unsafe-no-mask", "--relations", rel},
		{"policy", "check", "--policy", pol, "--relations", rel}, {"relations", "suggest", "--relations", rel}} {
		expect(t, p.run(nil, args...), cli.ExitOK)
	}
}

func TestYesDoesNotAllowAnotherDatabase(t *testing.T) {
	p, _ := twoProjects(t)
	name, db := newDatabase(t, strings.Split(members, ";")[0])
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", name)
	args := []string{membersSeed, "--load", "--yes", sameServer}
	expect(t, p.run(nil, args...), cli.ExitFailure, "is for database")
	expect(t, p.run(press(step{text: whatToDo, keys: enter}), args...), cli.ExitFailure, "Nothing was loaded.")
	if n := number(t, db, "SELECT COUNT(*) FROM members"); n != 0 {
		t.Errorf("%d rows were loaded", n)
	}
	expect(t, p.run(nil, membersSeed, "--load", sameServer, anyway), cli.ExitFailure, "needs --yes")
	expect(t, p.run(nil, membersSeed, "--load", "--yes", anyway), cli.ExitFailure, "same MySQL server as the source")
	expect(t, p.run(nil, append(args, anyway)...), cli.ExitOK, "loaded into")
}

// A file from before the check has no name. It keeps working and gets the name with
// the next save.
func TestFileWithoutDatabases(t *testing.T) {
	database, db := newDatabase(t, members)
	start := func() *project {
		p := newProjectDir(t, database)
		p.put(oldFile)
		return p
	}
	p := start()
	for _, args := range [][]string{{membersSeed}, {"policy", "check"}, {"relations", "suggest"}} {
		expect(t, p.run(nil, args...), cli.ExitOK)
	}
	out := p.run(press(), membersSeed)
	expect(t, out, cli.ExitOK, "DONE", "No database name in rowpull.json yet. To add it: rowpull init "+membersSeed)
	if p.text() != oldFile {
		t.Error("a plain export changed the file")
	}
	const added = "saved in rowpull.json"
	const list = "Your decisions so far"
	expect(t, p.run(press(step{text: list, keys: "\x03"}), "init", membersSeed), cli.ExitFailure, "Cancelled.")
	if p.text() != oldFile {
		t.Error("a cancelled init changed the file")
	}
	expect(t, p.run(press(step{text: list, keys: enter}), "init", membersSeed), cli.ExitOK, added, "0 decisions changed")
	p.wantDatabases(database)
	p = start()
	expect(t, p.run(press(step{text: list, keys: enter}), "init", membersSeed, anyway), cli.ExitOK, "0 decisions changed")
	p.wantDatabases()
	p = start()
	expect(t, p.run(nil, "init"), cli.ExitOK, `added database "`+database+`" to rowpull.json`)
	p.wantDatabases(database)

	p = start() // A new column makes the export save the file anyway.
	mustExec(t, db, "ALTER TABLE members ADD COLUMN note VARCHAR(20)")
	out = p.run(answer(enter), membersSeed)
	expect(t, out, cli.ExitOK, added, "DONE")
	if strings.Contains(out.stderr, "No database name") {
		t.Errorf("the advice is outdated:\n%s", out.stderr)
	}
	p.wantDatabases(database)
}

func TestInitWithoutATerminalSavesTheDatabase(t *testing.T) {
	database, _ := newDatabase(t, members)
	p := newProjectDir(t, database)
	expect(t, p.run(nil, "init"), cli.ExitOK, "creating rowpull.json")
	p.wantDatabases(database)
}

func TestPickerWaitsForTheCheck(t *testing.T) {
	p, _ := twoProjects(t)
	out := p.run(press(step{text: whatToDo, keys: enter}), "members")
	expect(t, out, cli.ExitFailure, "Cancelled.")
	if strings.Contains(out.stderr, "7311") {
		t.Errorf("ids before the answer:\n%s", out.stderr)
	}
	out = p.run(press(step{text: whatToDo, keys: down + enter}, step{text: "Which id of members?", keys: enter}), "members")
	expect(t, out, cli.ExitOK, "DONE")
	if n := strings.Count(out.stderr, "ROWPULL "); n != 1 {
		t.Errorf("%d headers:\n%s", n, out.stderr)
	}
}

func TestPolicyCheckAsksOnATerminal(t *testing.T) {
	p, _ := twoProjects(t)
	for _, args := range [][]string{{"policy", "check"}, {"relations", "suggest"}} {
		out := p.run(press(step{text: whatToDo, keys: enter}), args...)
		expect(t, out, cli.ExitFailure, "Cancelled.")
		if out.stdout != "" {
			t.Errorf("%v goes on: %s", args, out.stdout)
		}
		expect(t, p.run(press(step{text: whatToDo, keys: down + enter}), args...), cli.ExitOK)
	}
}

// While a question waits, the source has no connection and so no transaction of rowpull.
func TestDatabaseQuestionsHoldNoConnection(t *testing.T) {
	p, other := twoProjects(t)
	root := admin(t)
	free := func() {
		if n := number(t, root, "SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE USER = 'reader' AND DB = '"+other+"'"); n != 0 {
			t.Errorf("%d connections are open", n)
		}
	}
	expect(t, p.run(press(step{text: whatToDo, keys: enter, before: free}), membersSeed), cli.ExitFailure, "Cancelled.")
	p = newProjectDir(t, other)
	p.asks = true
	expect(t, p.run(press(step{text: useDatabase, keys: esc, before: free}), membersSeed), cli.ExitFailure, "Cancelled.")
}

// The advice names what the address really comes from.
func TestAdviceNamesTheVariable(t *testing.T) {
	p, other := twoProjects(t)
	p.put(strings.Replace(p.text(), `"version": 1,`, `"version": 1, "source_env": "CLUB_DSN",`, 1))
	p.env["CLUB_DSN"] = readerDSN(other)
	out := p.run(press(step{text: whatToDo, keys: esc}), membersSeed)
	expect(t, out, cli.ExitFailure, "CLUB_DSN='user:password@tcp(host:3306)/")
	if strings.Contains(out.stderr, "ROWPULL_DSN") || strings.Contains(out.stderr, "source_env") {
		t.Errorf("wrong advice:\n%s", out.stderr)
	}
	expect(t, p.run(nil, membersSeed), cli.ExitFailure, "but CLUB_DSN leads to", "Set CLUB_DSN")
	out = p.run(press(step{text: whatToDo, keys: esc}), membersSeed, "--dsn", readerDSN(other))
	expect(t, out, cli.ExitFailure, "correct --dsn")
	if strings.Contains(out.stderr, "CLUB_DSN") {
		t.Errorf("wrong advice:\n%s", out.stderr)
	}
	expect(t, p.run(nil, membersSeed, "--dsn", readerDSN(other)), cli.ExitFailure, "but --dsn leads to")
}

func TestDatabaseQuestionsOnADumbTerminal(t *testing.T) {
	const menu = "Type a number"
	p, other := twoProjects(t)
	p.dumb = true
	own := p.file().Databases[0]
	expect(t, p.run(press(step{text: menu, keys: "\n"}), membersSeed), cli.ExitFailure, "1) Cancel", "2) Use it this once", "3) Always", "Cancelled.")
	expect(t, p.run(press(step{text: menu, keys: "3\n"}), membersSeed), cli.ExitOK, "DONE")
	p.wantDatabases(own, other)
	p = newProjectDir(t, other)
	p.dumb, p.asks = true, true
	expect(t, p.run(press(step{text: menu, keys: "2\n"}), membersSeed), cli.ExitFailure, "1) Yes", filepath.Join(filepath.Base(p.dir), config.Name), "Cancelled.")
	expect(t, p.run(press(step{text: menu, keys: "\n"}, step{text: menu, keys: "\n"}), membersSeed), cli.ExitOK, "DONE")
	p.wantDatabases(other)
}

// A connection string in the wrong place must not come back on the screen.
func TestDatabasesNeverShowAConnectionString(t *testing.T) {
	p := newProjectDir(t, source)
	p.put(`{"version": 1, "databases": ["root:hunter2@tcp(db.internal:3306)/shop"], "tables": {}}`)
	for _, in := range []*user{nil, press()} {
		out := p.run(in, "orders:48213")
		expect(t, out, cli.ExitFailure, "never a connection string")
		if strings.Contains(out.stderr, "hunter2") || strings.Contains(out.stderr, "internal") {
			t.Errorf("it is shown:\n%s", out.stderr)
		}
	}
}
