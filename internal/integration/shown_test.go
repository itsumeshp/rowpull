package integration

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

const (
	askShown  = "Hide them?"
	shownKeep = `{"action": "keep", "personal": true}`
)

// originals are values that no message may ever show.
var originals = []string{"ap.1991", "9198123456", "918800112233"}

// oldNames is a file from version 0.3.0, which did not understand joined and numbered
// names. The table profiles is not a part of the record.
func oldNames(t *testing.T) *project {
	t.Helper()
	needMySQL(t)
	name, _ := newDatabase(t, `
		CREATE TABLE subscribers (email_id VARCHAR(190) PRIMARY KEY, plan INT NOT NULL);
		CREATE TABLE orders (id INT PRIMARY KEY, email_id VARCHAR(190) NOT NULL, phone1 BIGINT NOT NULL, mobileno BIGINT NOT NULL,
			total DECIMAL(10,2) NOT NULL, FOREIGN KEY (email_id) REFERENCES subscribers (email_id));
		CREATE TABLE profiles (id INT PRIMARY KEY, accountnumber BIGINT NOT NULL);
		INSERT INTO subscribers VALUES ('ap.1991@example.test', 3);
		INSERT INTO orders VALUES (48213, 'ap.1991@example.test', 919812345670, 919812345671, 120.43);
		INSERT INTO profiles VALUES (1, 918800112233);`)
	p := newProjectDir(t, name)
	p.put(`{
  "version": 1,
  "databases": ["` + name + `"],
  "tables": {
    "orders": { "id": "keep", "email_id": "keep", "phone1": "keep", "mobileno": "keep", "total": "keep" },
    "profiles": { "id": "keep", "accountnumber": "keep" },
    "subscribers": { "email_id": "keep", "plan": "keep" }
  }
}
`)
	p.write(p.file()) // In the format of rowpull, so that every other change shows.
	return p
}

// quiet runs a command and checks that it shows no original.
func (p *project) quiet(in *user, args ...string) output {
	p.t.Helper()
	out := p.run(in, args...)
	messages := out.stderr
	if len(args) > 1 {
		messages += out.stdout // Not the SQL of an export.
	}
	for _, original := range originals {
		if strings.Contains(messages, original) {
			p.t.Errorf("%v shows %s:\n%s", args, original, messages)
		}
	}
	return out
}

func TestShownPersonalWarns(t *testing.T) {
	p := oldNames(t)
	before := p.text()
	const text = "4 columns look personal, but are copied as they are: orders.email_id, orders.phone1, orders.mobileno, and 1 more."
	const how = "To change it, run in a terminal: rowpull init orders:48213"
	out := p.quiet(nil, "orders:48213")
	t.Log(out.stderr)
	expect(t, out, cli.ExitOK, "warning: "+text+" "+how)
	expect(t, p.quiet(nil, "orders:48213", "--dry-run"), cli.ExitOK, "warning: "+text+" "+how)
	expect(t, p.quiet(press(), "orders:48213", "--dry-run"), cli.ExitOK, "4 columns look personal", "TOTAL")
	expect(t, p.quiet(press(), "orders:48213"), cli.ExitOK, "4 columns look personal", "DONE")

	// Init and the check look at all tables.
	expect(t, p.quiet(nil, "init", "orders:48213"), cli.ExitOK, "warning: 5 columns look personal", "and 2 more", how)
	out = p.quiet(nil, "policy", "check")
	t.Log(out.stdout)
	for _, column := range []string{"orders.email_id", "orders.phone1", "orders.mobileno", "profiles.accountnumber", "subscribers.email_id"} {
		expect(t, out, cli.ExitOK, "warning: "+column+" looks personal, but is copied as it is. Use a mask.", shownKeep)
	}
	if strings.Contains(out.stdout, "orders.total") {
		t.Errorf("a total is not personal:\n%s", out.stdout)
	}

	// A policy file of its own has no questions, so the text says how to edit it.
	file := writeFile(t, "policy.json", []byte(`{"version": 1, "tables": {"orders": {"id": "keep", "email_id": "keep", "phone1": `+shownKeep+`, "mobileno": "keep", "total": "keep"},
		"profiles": {"id": "keep", "accountnumber": "keep"}, "subscribers": {"email_id": "keep", "plan": "keep"}}}`))
	out = p.quiet(nil, "orders:48213", "--policy", file)
	expect(t, out, cli.ExitOK, "warning: 3 columns look personal, but are copied as they are: orders.email_id, orders.mobileno, subscribers.email_id. Use a mask.", shownKeep)
	if strings.Contains(out.stderr, "rowpull init") {
		t.Errorf("init cannot change this file:\n%s", out.stderr)
	}
	if p.text() != before {
		t.Errorf("the file changed without a question:\n%s", p.text())
	}
}

// A dry run that would be refused still says what looks personal.
func TestShownPersonalWarnsWhenBlocked(t *testing.T) {
	p := oldNames(t)
	p.put(strings.Replace(p.text(), `"total": "keep"`, `"total": "review"`, 1))
	for _, in := range []*user{nil, press()} {
		expect(t, p.quiet(in, "orders:48213", "--dry-run"), cli.ExitFailure, "4 columns look personal", "orders.total")
	}
}

func TestHideShownPersonal(t *testing.T) {
	p := oldNames(t)
	before := p.text()
	// Leaving at the question, or at the list after it, changes nothing.
	expect(t, p.quiet(press(step{text: askShown, keys: esc}), "init", "orders:48213"), cli.ExitFailure, "Cancelled.")
	expect(t, p.quiet(press(step{text: askShown, keys: enter}, step{text: reviewTitle, keys: esc}), "init", "orders:48213"), cli.ExitFailure, "Cancelled.")
	expect(t, p.quiet(press(step{text: askShown, keys: down + enter}, step{text: reviewTitle, keys: esc}), "init", "orders:48213"), cli.ExitFailure, "Cancelled.")
	if p.text() != before {
		t.Fatalf("the file changed after a cancel:\n%s", p.text())
	}

	out := p.quiet(press(step{text: askShown, keys: enter}, step{text: reviewTitle, keys: enter}), "init", "orders:48213")
	t.Log(out.stderr)
	expect(t, out, cli.ExitOK, "5 columns look personal", "5 decisions changed")
	if orders := p.actions("orders"); orders["email_id"] != mask.Email || orders["phone1"] != mask.Hash || orders["total"] != mask.Keep || p.actions("subscribers")["email_id"] != mask.Email {
		t.Errorf("got %v, %v", orders, p.actions("subscribers"))
	}
	out = p.quiet(press(), "orders:48213")
	expect(t, out, cli.ExitOK, "DONE")
	if strings.Contains(out.stderr, "personal, but") {
		t.Errorf("still warns:\n%s", out.stderr)
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "orders-48213.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, original := range originals {
		if strings.Contains(string(data), original) {
			t.Errorf("the copy holds %s", original)
		}
	}
	emails := regexp.MustCompile(`u\w+@example\.test`).FindAllString(string(data), -1)
	if len(emails) != 2 || emails[0] != emails[1] {
		t.Errorf("the order and its subscriber are not linked: %v", emails)
	}
	if out := p.run(nil, "policy", "check"); out.code != cli.ExitOK || strings.Contains(out.stdout, "warning") {
		t.Errorf("the check still warns:\n%s", out.stdout)
	}
}

func TestShowPersonalOnPurpose(t *testing.T) {
	p := oldNames(t)
	p.put(strings.Replace(p.text(), `"phone1": "keep"`, `"phone1": {"action": "keep", "allow_leftovers": true}`, 1))
	out := p.quiet(press(step{text: askShown, keys: down + enter}, step{text: reviewTitle, keys: enter}), "init", "orders:48213")
	expect(t, out, cli.ExitOK, "5 decisions changed")
	for _, line := range []string{`"email_id": ` + shownKeep, `"mobileno": ` + shownKeep, `"phone1": {"action": "keep", "allow_leftovers": true, "personal": true}`, `"total": "keep"`} {
		if !strings.Contains(p.text(), line) {
			t.Errorf("no %s in\n%s", line, p.text())
		}
	}
	after := p.text()
	for _, args := range [][]string{{"orders:48213"}, {"orders:48213", "--dry-run"}, {"policy", "check"}, {"init", "orders:48213"}} {
		if out := p.run(nil, args...); out.code != cli.ExitOK || strings.Contains(out.stdout+out.stderr, "personal, but") {
			t.Errorf("%v still warns:\n%s%s", args, out.stdout, out.stderr)
		}
	}
	// Nobody is asked again.
	out = p.quiet(press(step{text: reviewTitle, keys: enter}), "init", "orders:48213")
	expect(t, out, cli.ExitOK, "0 decisions changed")
	if strings.Contains(out.stderr, askShown) || p.text() != after {
		t.Errorf("asked again:\n%s", out.stderr)
	}
}

// Both questions of an old file, one after the other.
func TestBirthsAndShownPersonal(t *testing.T) {
	p := movedBirths(t)
	f := p.file()
	f.Policy.Tables["users"]["email"] = mask.Decision{Action: mask.Keep}
	p.write(f)
	in := press(step{text: "Hide them completely?", keys: enter}, step{text: "Hide it?", keys: enter}, step{text: reviewTitle, keys: enter})
	expect(t, p.run(in, "init", "invoices:1"), cli.ExitOK, "1 column looks personal, but is copied as it is: users.email.", "3 decisions changed")
	users := p.actions("users")
	if users["email"] != mask.Email || users["dob"] != mask.Fixed {
		t.Errorf("got %v", users)
	}
	// A cancel at the second question also drops the first answer.
	p.write(f)
	before := p.text()
	in = press(step{text: "Hide them completely?", keys: enter}, step{text: "Hide it?", keys: esc})
	expect(t, p.run(in, "init", "invoices:1"), cli.ExitFailure, "Cancelled.")
	if p.text() != before {
		t.Error("the file changed after a cancel")
	}
}

// What cannot be hidden is not in the question, and the warning stays. No mask gives
// different dates of birth, which the unique index needs.
func TestOnlyWhatCanBeHiddenIsAsked(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE pupils (id INT PRIMARY KEY, dob DATE NOT NULL UNIQUE, birthday DATE NULL);
		INSERT INTO pupils VALUES (1, '2012-02-03', '2012-02-03')`)
	p := newProjectDir(t, database)
	p.put(`{"version": 1, "databases": ["` + database + `"], "tables": {"pupils": {"id": "keep", "dob": "date_shift", "birthday": "date_shift"}}}`)
	out := p.run(press(step{text: "Hide it completely?", keys: enter}, step{text: reviewTitle, keys: enter}), "init")
	expect(t, out, cli.ExitOK, "A date of birth is moved, not hidden: pupils.birthday.", "1 decision changed")
	out = p.run(press(step{text: reviewTitle, keys: enter}), "init")
	if out.code != cli.ExitOK || strings.Contains(out.stderr, "Hide it") {
		t.Errorf("asks about something that cannot be done:\n%s", out.stderr)
	}
	expect(t, p.run(nil, "pupils:1"), cli.ExitOK, "A date of birth is moved, not hidden: pupils.dob.")
}

// A tick is a decision by name, so it needs no warning later.
func TestTickedPersonalColumnGetsTheMark(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE stalls (id INT PRIMARY KEY, phone1 BIGINT NOT NULL, title VARCHAR(40), contact BIGINT NOT NULL);
		INSERT INTO stalls VALUES (1, 919812345670, 'x', 919812345671)`)
	tick := func(column string, open ...step) *user {
		return press(append(open, step{text: "Tick", keys: column + space}, step{text: "Copy its real values?", keys: "y"},
			step{text: "[x] " + column, keys: enter}, step{text: isRight, keys: enter})...)
	}
	list := step{text: question, keys: down + enter}

	p := newProjectDir(t, database)
	out := p.quiet(tick("phone1", list, step{text: "Tick", keys: "title" + space}, step{text: "[x] title", keys: esc}), "stalls:1")
	expect(t, out, cli.ExitOK, "DONE")
	columns := p.file().Policy.Tables["stalls"]
	if columns["phone1"] != (mask.Decision{Action: mask.Keep, Personal: true}) || columns["title"] != (mask.Decision{Action: mask.Keep}) || !columns["contact"].Masks() {
		t.Errorf("got %+v", columns)
	}
	if strings.Contains(out.stderr, "personal, but") {
		t.Errorf("warns about a decision:\n%s", out.stderr)
	}

	// The same in the later list. There the names that are hidden start without a tick.
	p = newProjectDir(t, database)
	expect(t, p.run(answer(enter), "init", "stalls:1"), cli.ExitOK, "SAVED")
	if columns := p.file().Policy.Tables["stalls"]; !columns["contact"].Masks() || strings.Contains(p.text(), `"personal"`) {
		t.Errorf("hiding everything gave %+v", columns)
	}
	in := press(step{text: reviewTitle, keys: "phone1" + space}, step{text: "Copy its real values?", keys: "y"}, step{text: "[x] phone1", keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "init", "stalls:1"), cli.ExitOK, "1 decision changed")
	if d := p.file().Policy.Tables["stalls"]["phone1"]; !d.Personal {
		t.Errorf("got %+v", d)
	}
	if out := p.quiet(nil, "stalls:1"); out.code != cli.ExitOK || strings.Contains(out.stderr, "personal, but") {
		t.Errorf("warns about a decision:\n%s", out.stderr)
	}
}

// Without a question a contact would go into the copy, since numbers are kept.
func TestUnclearContactIsHidden(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE vendors (id INT PRIMARY KEY, contact BIGINT NOT NULL, emergency_contact BIGINT NULL, gst_no BIGINT NOT NULL, contact_count INT NOT NULL);
		INSERT INTO vendors VALUES (1, 919812345670, 919812345671, 918800112233, 77)`)
	p := newProjectDir(t, database)
	expect(t, p.quiet(answer(enter), "vendors:1"), cli.ExitOK, "DONE")
	data, err := os.ReadFile(filepath.Join(p.dir, "vendors-1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(originals, func(o string) bool { return strings.Contains(string(data), o) }) || !strings.Contains(string(data), "77") {
		t.Errorf("not as expected:\n%s", data)
	}
	if !p.has(config.Name) || strings.Contains(p.text(), `"personal"`) {
		t.Errorf("nobody chose to show anything:\n%s", p.text())
	}
}

// Allowing leftovers keeps the mark that is there.
func TestLeftoverAnswerKeepsTheMark(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE members (id INT PRIMARY KEY, email VARCHAR(100) NOT NULL, backup_email VARCHAR(100) NOT NULL);
		INSERT INTO members VALUES (1, 'ap.1991@example.test', 'ap.1991@example.test')`)
	p := newProjectDir(t, database)
	p.put(`{"version": 1, "databases": ["` + database + `"], "tables": {"members": {"id": "keep", "email": "email", "backup_email": ` + shownKeep + `}}}`)
	expect(t, p.quiet(press(step{text: "What should happen with this column?", keys: down + enter}), "members:1"), cli.ExitOK, "DONE")
	if d := p.file().Policy.Tables["members"]["backup_email"]; !d.Personal || !d.AllowLeftovers {
		t.Errorf("got %+v", d)
	}
}

// A column without a personal name that is linked to one changes with it, and the
// question says so.
func TestLinkedColumnsAreNamed(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE accounts (login VARCHAR(100) PRIMARY KEY);
		CREATE TABLE visits (id INT PRIMARY KEY, opened VARCHAR(100) NOT NULL, FOREIGN KEY (opened) REFERENCES accounts (login));
		INSERT INTO accounts VALUES ('ap.1991'); INSERT INTO visits VALUES (1, 'ap.1991')`)
	p := newProjectDir(t, database)
	p.put(`{"version": 1, "databases": ["` + database + `"], "tables": {"accounts": {"login": "keep"}, "visits": {"id": "keep", "opened": "keep"}}}`)
	list := step{text: reviewTitle, keys: enter}
	before := p.text()
	out := p.quiet(press(step{text: "Hide it?", keys: down + enter}, list), "init", "visits:1")
	expect(t, out, cli.ExitOK, "Hiding also changes what is linked to them: visits.opened.", "1 decision changed")
	if tables := p.file().Policy.Tables; !tables["accounts"]["login"].Personal || tables["visits"]["opened"].Personal {
		t.Errorf("got %+v", tables)
	}
	p.put(before)
	expect(t, p.quiet(press(step{text: "Hide it?", keys: enter}, list), "init", "visits:1"), cli.ExitOK, "2 decisions changed")
	expect(t, p.quiet(nil, "visits:1"), cli.ExitOK)
	if a, v := p.actions("accounts")["login"], p.actions("visits")["opened"]; a != mask.Hash || v != mask.Hash {
		t.Errorf("got %s and %s", a, v)
	}
}

// Older versions kept a number called contact without a question. A new file asks about
// it, so an old one gets a warning, and init can hide it.
func TestOldContactNumber(t *testing.T) {
	needMySQL(t)
	name, _ := newDatabase(t, `
		CREATE TABLE orders (id INT PRIMARY KEY, contact BIGINT NOT NULL, contact_id BIGINT NOT NULL, total INT NOT NULL);
		INSERT INTO orders VALUES (48213, 919812345672, 7, 120);`)
	p := newProjectDir(t, name)
	p.put(`{"version": 1, "databases": ["` + name + `"], "tables": {"orders": {"id": "keep", "contact": "keep", "contact_id": "keep", "total": "keep"}}}`)
	const text = "1 column looks personal, but is copied as it is: orders.contact."
	expect(t, p.quiet(nil, "orders:48213"), cli.ExitOK, "warning: "+text)
	expect(t, p.quiet(press(step{text: "Hide it?", keys: enter}, step{text: reviewTitle, keys: enter}), "init", "orders:48213"), cli.ExitOK, "1 decision changed")
	out := p.quiet(nil, "orders:48213")
	if out.code != cli.ExitOK || strings.Contains(out.stdout, "9198123456") || strings.Contains(out.stderr, "looks personal") {
		t.Errorf("exit %d\n%s\n%s", out.code, out.stdout, out.stderr)
	}
}
