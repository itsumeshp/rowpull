package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// The names say nothing, and no list of words will ever know them all.
const (
	valuesSchema = `CREATE TABLE fairs (id INT PRIMARY KEY, kontakt VARCHAR(80), telefoon BIGINT, extra JSON, title VARCHAR(40));
		INSERT INTO fairs VALUES (1, 'asha@corp.co', 9876501234, '{"ref": "4539 1488 0343 6467"}', 'Book fair')`
	holdsPersonal = "A visible column holds personal data."
)

func valuesPolicy(t *testing.T, kontakt, telefoon, extra string) string {
	t.Helper()
	return writeFile(t, "policy.json", []byte(`{"version": 1, "tables": {"fairs": {"id": "keep", "title": "keep", "kontakt": `+kontakt+
		`, "telefoon": `+telefoon+`, "extra": `+extra+`}}}`))
}

func TestPersonalValuesBlock(t *testing.T) {
	needMySQL(t)
	src, _ := newDatabase(t, valuesSchema)
	const keep, accept = `"keep"`, `{"action": "keep", "personal": true}`
	const mail, card, phone = "fairs.kontakt (keep): 1 row(s) with an email address", "fairs.extra (keep): 1 row(s) with a card number",
		"warning: fairs.telefoon (keep): 1 row(s) with what looks like a phone number"
	secret := func(out string) bool {
		return strings.Contains(out, "corp.co") || strings.Contains(out, "98765") || strings.Contains(out, "4539")
	}
	pol := valuesPolicy(t, keep, keep, keep)
	for _, dry := range []bool{false, true} {
		dir := t.TempDir()
		args := []string{"fairs:1", "--policy", pol, "--out", filepath.Join(dir, "slice.sql")}
		if dry {
			args = []string{"fairs:1", "--policy", pol, "--dry-run"}
		}
		out := command(t, src, stableKey, args...)
		expect(t, out, cli.ExitFailure, mail, card, phone, "nothing was exported", `"personal": true`)
		if dry != strings.Contains(out.stdout, mail) || secret(out.stdout+out.stderr) || strings.Contains(out.stderr, "title") {
			t.Errorf("dry run %v:\n%s\n%s", dry, out.stdout, out.stderr)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
			t.Errorf("left %v, %v", files, err)
		}
	}

	// Accepting one column does not accept the others.
	out := command(t, src, stableKey, "fairs:1", "--policy", valuesPolicy(t, accept, keep, keep))
	expect(t, out, cli.ExitFailure, card)
	if strings.Contains(out.stderr, mail) {
		t.Errorf("reports an accepted column:\n%s", out.stderr)
	}
	// A phone number is a guess, so it stops nothing.
	if out = command(t, src, stableKey, "fairs:1", "--policy", valuesPolicy(t, `"redact"`, keep, accept)); out.code != cli.ExitOK || !strings.Contains(out.stderr, phone) {
		t.Errorf("exit %d\n%s", out.code, out.stderr)
	}
	if out = command(t, src, stableKey, "fairs:1", "--policy", valuesPolicy(t, accept, accept, accept)); out.code != cli.ExitOK || strings.Contains(out.stderr, "(keep)") {
		t.Errorf("exit %d\n%s", out.code, out.stderr)
	}
	if out = command(t, src, nil, "fairs:1", "--unsafe-no-mask"); out.code != cli.ExitOK || strings.Contains(out.stderr, "email address") {
		t.Errorf("the check ran without a policy: exit %d\n%s", out.code, out.stderr)
	}
}

func TestPersonalValuesAsk(t *testing.T) {
	database, _ := newDatabase(t, valuesSchema)
	for name, tt := range map[string]struct {
		keys string
		code int
		want mask.Decision
	}{
		"hide":   {enter, cli.ExitOK, mask.Decision{Action: mask.Redact}},
		"leave":  {down + enter, cli.ExitOK, mask.Decision{Action: mask.Keep, Personal: true}},
		"cancel": {down + down + enter, cli.ExitFailure, mask.Decision{Action: mask.Keep}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProjectDir(t, database)
			expect(t, p.run(answer(enter), "init", "fairs:1"), cli.ExitOK, "SAVED")
			f := p.file() // As an older version could have left it.
			f.Policy.Tables["fairs"]["kontakt"] = mask.Decision{Action: mask.Keep}
			p.write(f)
			out := p.run(press(step{text: holdsPersonal, keys: tt.keys}), "fairs:1")
			expect(t, out, tt.code, "fairs.kontakt holds an email address in 1 row")
			if got := p.file().Policy.Tables["fairs"]["kontakt"]; got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if strings.Contains(out.stderr, "corp.co") {
				t.Errorf("shows the value:\n%s", out.stderr)
			}
			if tt.code == cli.ExitOK { // Nobody is asked twice, and scripts work as well.
				if again := p.quiet(nil, "fairs:1"); again.code != cli.ExitOK || strings.Contains(again.stderr, "email address") {
					t.Errorf("exit %d\n%s", again.code, again.stderr)
				}
			}
		})
	}
}

// What a column holds besides a hidden value is named as well, before somebody accepts it.
func TestPersonalValuesBesideLeftovers(t *testing.T) {
	needMySQL(t)
	src, _ := newDatabase(t, `CREATE TABLE people (id INT PRIMARY KEY, email VARCHAR(80), memo VARCHAR(80));
		INSERT INTO people VALUES (1, 'asha@example.test', 'asha@example.test 4539 1488 0343 6467')`)
	pol := func(memo string) string {
		return writeFile(t, "policy.json", []byte(`{"version": 1, "tables": {"people": {"id": "keep", "email": "email", "memo": `+memo+`}}}`))
	}
	const leftover, card = "people.memo (keep): 1 row(s) with an original of people.email", "people.memo (keep): 1 row(s) with a card number"
	expect(t, command(t, src, stableKey, "people:1", "--policy", pol(`"keep"`)), cli.ExitFailure, leftover, card)
	if out := command(t, src, stableKey, "people:1", "--policy", pol(`"keep"`), "--dry-run"); !strings.Contains(out.stdout, card) {
		t.Errorf("not in the dry run:\n%s", out.stdout)
	}
	// An older answer was about the hidden value only. It still counts, but not in silence.
	out := command(t, src, stableKey, "people:1", "--policy", pol(`{"action": "keep", "allow_leftovers": true}`))
	if out.code != cli.ExitOK || !strings.Contains(out.stderr, "warning: "+card) {
		t.Errorf("exit %d\n%s", out.code, out.stderr)
	}

	p := newProjectDir(t, src)
	expect(t, p.run(answer(enter), "init", "people:1"), cli.ExitOK, "SAVED")
	f := p.file()
	f.Policy.Tables["people"]["memo"] = mask.Decision{Action: mask.Keep}
	p.write(f)
	expect(t, p.run(press(step{text: "CHECK THIS", keys: down + enter}), "people:1"), cli.ExitOK,
		"people.memo shows a value of people.email in 1 row", "people.memo holds a card number in 1 row")
	if got := p.file().Policy.Tables["people"]["memo"]; got != (mask.Decision{Action: mask.Keep, AllowLeftovers: true, Personal: true}) {
		t.Errorf("got %+v", got)
	}
}

// Nobody can accept a column that was not on the screen.
func TestPersonalValuesThatDoNotFit(t *testing.T) {
	var columns, values []string
	for i := range 12 {
		columns = append(columns, fmt.Sprintf("part_%02d VARCHAR(40)", i))
		values = append(values, "'asha@corp.co'")
	}
	database, _ := newDatabase(t, "CREATE TABLE plans (id INT PRIMARY KEY, "+strings.Join(columns, ", ")+"); INSERT INTO plans VALUES (1, "+strings.Join(values, ", ")+")")
	start := func() *project {
		p := newProjectDir(t, database)
		expect(t, p.run(answer(enter), "init", "plans:1"), cli.ExitOK, "SAVED")
		f := p.file()
		for i := range 12 {
			f.Policy.Tables["plans"][fmt.Sprintf("part_%02d", i)] = mask.Decision{Action: mask.Keep}
		}
		p.write(f)
		return p
	}
	accepted := func(p *project) (n int) {
		for _, d := range p.file().Policy.Tables["plans"] {
			if d.Personal {
				n++
			}
		}
		return n
	}
	p := start()
	r := p.terminal(80, 24, "plans:1")
	screen := r.waitFor("What should happen")
	if !strings.Contains(screen, "part_07") || strings.Contains(screen, "part_08") || !strings.Contains(screen, "+ 4 more") {
		t.Errorf("got:\n%s", screen)
	}
	r.press(down + enter)
	r.waitFor("part_11 holds")
	if n := accepted(p); n != 8 {
		t.Errorf("%d columns accepted, 8 were shown", n)
	}
	r.press(down + enter)
	r.end(0, "DONE")
	if n := accepted(p); n != 12 {
		t.Errorf("%d columns accepted", n)
	}
	// Hiding is safe, so one answer is enough for all.
	p = start()
	r = p.terminal(80, 24, "plans:1")
	r.waitFor("What should happen")
	r.press(enter)
	r.end(0, "DONE")
	if got := p.kept(); got != "" {
		t.Errorf("real: %s", got)
	}
}
