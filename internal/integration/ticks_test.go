package integration

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// booths has equal names in several tables, settings, dates and a person.
const booths = `CREATE TABLE halls (id INT PRIMARY KEY, name VARCHAR(50) NOT NULL, theme_color VARCHAR(20) NOT NULL, created_at DATETIME NOT NULL);
CREATE TABLE booths (id INT PRIMARY KEY, hall_id INT NOT NULL, name VARCHAR(50) NOT NULL, theme_color VARCHAR(20) NOT NULL, layout VARCHAR(20) NOT NULL, created_at DATETIME NOT NULL,
  CONSTRAINT booths_hall FOREIGN KEY (hall_id) REFERENCES halls (id));
CREATE TABLE visitors (id INT PRIMARY KEY, booth_id INT NOT NULL, name VARCHAR(50) NOT NULL, email VARCHAR(100) NOT NULL, created_at DATETIME NOT NULL,
  CONSTRAINT visitors_booth FOREIGN KEY (booth_id) REFERENCES booths (id));
INSERT INTO halls VALUES (1, 'North', '#ff0000', '2024-01-01');
INSERT INTO booths VALUES (1, 1, 'Corner', '#00ff00', 'open', '2024-01-02');
INSERT INTO visitors VALUES (1, 1, 'Asha Example', 'asha@example.test', '2024-01-03');`

const (
	tickTitle   = "Tick what may be copied"
	reviewTitle = "Your decisions so far"
	seedHall    = "halls:1"
)

func newBooths(t *testing.T) (p *project, open step) {
	t.Helper()
	database, _ := newDatabase(t, booths)
	return newProjectDir(t, database), step{text: question, keys: down + down + down + enter}
}

// kept lists the columns with real values, without ids and links.
func (p *project) kept() string {
	p.t.Helper()
	var out []string
	for table := range p.file().Policy.Tables {
		for column, action := range p.actions(table) {
			if action == mask.Keep && column != "id" && !strings.HasSuffix(column, "_id") {
				out = append(out, table+"."+column)
			}
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestTicksAtTheStart(t *testing.T) {
	p, open := newBooths(t)
	out := p.run(press(open, step{text: tickTitle, keys: enter}, step{text: isRight, keys: enter}), seedHall)
	const want = "booths.layout booths.theme_color halls.theme_color"
	expect(t, out, cli.ExitOK, "DONE", "2 of 2 ticked", "[ ] Check these", "Real values (3)")
	if got := p.kept(); got != want {
		t.Errorf("real: %s\nwant: %s", got, want)
	}
	_, confirm, _ := strings.Cut(out.stderr, "Check this before it is saved.")
	for _, name := range strings.Fields(want) {
		if !strings.Contains(confirm, name) {
			t.Errorf("%s is not on the last screen:\n%s", name, confirm)
		}
	}
	for column, d := range p.file().Policy.Columns {
		if d.Action == mask.Keep {
			t.Errorf("the tick made a rule for %s, which covers later tables", column)
		}
	}
}

// No list of words knows every language and every short form.
func TestUnknownNamesStartHidden(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE fairs (id INT PRIMARY KEY, theme_color VARCHAR(20), vpa VARCHAR(80), nombre VARCHAR(80), sukunimi VARCHAR(80), extra JSON);
		INSERT INTO fairs VALUES (1, 'red', 'asha@examplebank', 'Asha', 'Example', '{"a": 1}')`)
	p := newProjectDir(t, database)
	in := press(step{text: question, keys: down + down + enter}, step{text: tickTitle, keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "fairs:1"), cli.ExitOK, "DONE", "Real values (1)")
	if got := p.kept(); got != "fairs.theme_color" {
		t.Errorf("real: %s", got)
	}
}

func TestTickWholeGroups(t *testing.T) {
	const checked = "booths.created_at booths.name halls.created_at halls.name visitors.created_at"
	for name, tt := range map[string]struct {
		list []step
		want string
	}{
		"only the unknown": {[]step{{text: tickTitle, keys: space + "\t" + space + enter}}, checked},
		"both":             {[]step{{text: tickTitle, keys: "\t" + space + enter}}, checked + " booths.layout booths.theme_color halls.theme_color"},
		"partial":          {[]step{{text: tickTitle, keys: "layout" + space + enter}}, "booths.theme_color halls.theme_color"},
		"partial, then all": {[]step{{text: tickTitle, keys: "layout" + space}, {text: "[ ] layout", keys: esc},
			{text: "[-] App data", keys: "\x1b[H" + space + enter}}, "booths.layout booths.theme_color halls.theme_color"},
	} {
		t.Run(name, func(t *testing.T) {
			p, open := newBooths(t)
			steps := append([]step{open}, tt.list...)
			expect(t, p.run(press(append(steps, step{text: isRight, keys: enter})...), seedHall), cli.ExitOK, "DONE")
			want := strings.Fields(tt.want)
			slices.Sort(want)
			if got := p.kept(); got != strings.Join(want, " ") {
				t.Errorf("real: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestNothingTickedNeedsNoSecondScreen(t *testing.T) {
	database, _ := newDatabase(t, "CREATE TABLE notes (id INT PRIMARY KEY, title VARCHAR(50)); INSERT INTO notes VALUES (1, 'x')")
	p := newProjectDir(t, database)
	out := p.run(press(step{text: question, keys: down + enter}, step{text: tickTitle, keys: enter}), "notes:1")
	expect(t, out, cli.ExitOK, "DONE")
	if strings.Contains(out.stderr, isRight) || strings.Contains(out.stderr, "App data") || p.kept() != "" {
		t.Errorf("real: %q\n%s", p.kept(), out.stderr)
	}
}

func TestGoingBackKeepsTicks(t *testing.T) {
	for name, back := range map[string]string{"Esc": esc, "option": down + enter} {
		t.Run(name, func(t *testing.T) {
			p, open := newBooths(t)
			in := press(open, step{text: tickTitle, keys: "layout" + space + enter}, step{text: isRight, keys: back},
				step{text: "[-] App data", keys: "email" + space}, step{text: "Copy its real values?", keys: "y"},
				step{text: "[x] email", keys: enter}, step{text: "Real values that look personal (1)", keys: enter})
			expect(t, p.run(in, "init", seedHall), cli.ExitOK, "SAVED")
			if got := p.kept(); strings.Contains(got, "layout") || !strings.Contains(got, "visitors.email") {
				t.Errorf("real: %s", got)
			}
		})
	}
}

func TestReviewMergesEqualNames(t *testing.T) {
	p, _ := newBooths(t)
	expect(t, p.run(answer(enter), "init", seedHall), cli.ExitOK, "SAVED")
	before := p.file()
	out := p.run(press(step{text: reviewTitle, keys: "name" + space}, step{text: "[x] name", keys: enter}, step{text: isRight, keys: enter}), "init", seedHall)
	expect(t, out, cli.ExitOK, "varchar in booths, halls", "2 decisions changed", "Real values (2)")
	if got := p.kept(); got != "booths.name halls.name" { // The name of a visitor has its own row.
		t.Errorf("real: %s", got)
	}
	// Now one of three dates is real, so there are two rows, and each changes alone.
	f := p.file()
	f.Policy.Tables["halls"]["created_at"] = mask.Decision{Action: mask.Keep}
	p.write(f)
	in := press(step{text: reviewTitle, keys: "created_at" + space}, step{text: "[x] created_at", keys: down + space}, step{text: "[ ] created_at", keys: enter},
		step{text: "Hidden from now on", keys: enter})
	expect(t, p.run(in, "init", seedHall), cli.ExitOK, "datetime in booths, visitors", "datetime in halls", "3 decisions changed")
	if got := p.kept(); got != "booths.created_at booths.name halls.name visitors.created_at" && got != "booths.name halls.created_at halls.name" {
		t.Errorf("real: %s", got)
	}
	if !maps.Equal(before.Policy.Columns, p.file().Policy.Columns) {
		t.Errorf("a rule changed: %v, was %v", p.file().Policy.Columns, before.Policy.Columns)
	}
}

func TestReviewCancelSavesNothing(t *testing.T) {
	p, _ := newBooths(t)
	expect(t, p.run(answer(enter), "init", seedHall), cli.ExitOK, "SAVED")
	path := filepath.Join(p.dir, config.Name)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, last := range map[string][]step{
		"Cancel":       {{text: isRight, keys: down + down + enter}},
		"Ctrl+C":       {{text: isRight, keys: "\x03"}},
		"end of input": {{text: isRight}},
		"back":         {{text: isRight, keys: esc}, {text: reviewTitle, keys: esc}},
	} {
		in := press(append([]step{{text: reviewTitle, keys: "name" + space + enter}}, last...)...)
		expect(t, p.run(in, "init", seedHall), cli.ExitFailure, "Cancelled.")
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: the file changed", name)
		}
	}
}

// More columns than the screen has room for.
func TestConfirmationThatDoesNotFit(t *testing.T) {
	var columns, names []string
	for i := range 60 {
		columns = append(columns, fmt.Sprintf("part_%02d_title VARCHAR(20)", i))
		names = append(names, fmt.Sprintf("plans.part_%02d_title", i))
	}
	database, _ := newDatabase(t, "CREATE TABLE plans (id INT PRIMARY KEY, "+strings.Join(columns, ", ")+"); INSERT INTO plans (id) VALUES (1)")
	for _, dumb := range []bool{false, true} {
		p := newProjectDir(t, database)
		p.dumb = dumb
		in := press(step{text: question, keys: down + enter}, step{text: tickTitle, keys: space + enter}, step{text: "more (d lists them)", keys: "d"},
			step{text: "1 to 20 of 61", keys: strings.Repeat(space, 3)}, step{text: "part_59_title", keys: esc}, step{text: isRight, keys: enter})
		if dumb {
			in = press(step{text: "Type a number", keys: "2\n"}, step{text: "Enter alone finishes", keys: "a\n"}, step{text: "[x] Check these", keys: "\n"}, step{text: "d for details, or q to go back", keys: "d\n"},
				step{text: "d for details", keys: "\n"})
		}
		out := p.run(in, "init", "plans:1")
		expect(t, out, cli.ExitOK, "SAVED", "more (d lists them)")
		_, confirm, _ := strings.Cut(out.stderr, "Check this before it is saved.")
		for _, name := range names {
			if !strings.Contains(confirm, name) {
				t.Errorf("%s is nowhere after the list", name)
			}
		}
	}
}

func TestTicksOnADumbTerminal(t *testing.T) {
	const list, menu = "Enter alone finishes", "Type a number"
	p, _ := newBooths(t)
	p.dumb = true
	in := press(step{text: menu, keys: "4\n"}, step{text: list, keys: "a b\n"}, step{text: "[ ] App data", keys: "6\n"}, step{text: "Copy its real values?", keys: "y\n"},
		step{text: list, keys: "\n"}, step{text: menu, keys: "2\n"}, step{text: "[ ] App data", keys: "\n"}, step{text: menu, keys: "1\n"})
	out := p.run(in, "init", seedHall)
	t.Log(out.stderr)
	expect(t, out, cli.ExitOK, "SAVED", "Real values that look personal (1)")
	if got := p.kept(); strings.Contains(got, "theme_color") || !strings.Contains(got, "halls.name") || strings.Count(got, "visitors.") != 2 {
		t.Errorf("real: %s", got)
	}
	expect(t, p.run(press(step{text: list, keys: "\n"}), "init", seedHall), cli.ExitOK, "0 decisions changed")
}
