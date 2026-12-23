package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/relations"
)

// fairs is an app with settings in text columns, a number that looks like a
// person by its name, and a log that knows people only by their phone.
const fairs = `CREATE TABLE users (id BIGINT UNSIGNED PRIMARY KEY AUTO_INCREMENT, name VARCHAR(100) NOT NULL, mobile_number VARCHAR(20) NULL, created_at DATETIME NOT NULL, KEY (mobile_number));
CREATE TABLE fairs (id BIGINT UNSIGNED PRIMARY KEY AUTO_INCREMENT, user_id BIGINT UNSIGNED NOT NULL, title VARCHAR(150) NOT NULL, event_type VARCHAR(40) NOT NULL,
  event_url VARCHAR(255) NOT NULL, theme_color VARCHAR(20) NOT NULL, status ENUM('draft','live') NOT NULL, is_mobile_verified TINYINT(1) NOT NULL, starts_at DATETIME NOT NULL,
  CONSTRAINT fairs_user FOREIGN KEY (user_id) REFERENCES users (id));
CREATE TABLE fair_fields (id BIGINT UNSIGNED PRIMARY KEY AUTO_INCREMENT, fair_id BIGINT UNSIGNED NOT NULL, option_name VARCHAR(100) NOT NULL, index_no INT NOT NULL, order_by INT NOT NULL,
  required VARCHAR(5) NOT NULL, CONSTRAINT fields_fair FOREIGN KEY (fair_id) REFERENCES fairs (id));
CREATE TABLE activity_logs (id BIGINT UNSIGNED PRIMARY KEY AUTO_INCREMENT, mobile_number VARCHAR(20) NOT NULL, activity VARCHAR(100) NOT NULL, KEY (mobile_number));
CREATE TABLE vouchers (code VARCHAR(20) PRIMARY KEY, amount INT NOT NULL);
CREATE TABLE halls (id INT PRIMARY KEY);
INSERT INTO users VALUES (1, 'Asha Example', '+1 555 0100 501', '2024-01-01'), (2, 'Ravi Example', '+1 555 0100 502', '2024-01-02'), (3, 'Mina Example', '+1 555 0100 503', '2024-01-03');
INSERT INTO fairs VALUES (22, 1, 'Spring fair', 'indoor', 'https://fairs.test/asha', '#ff8800', 'live', 1, '2024-03-01'), (24, 1, 'Autumn fair', 'outdoor', 'https://fairs.test/asha-2', '#2244aa', 'live', 0, '2024-09-01');
INSERT INTO fair_fields VALUES (1, 24, 'Stall size', 1, 1, 'yes'), (2, 24, 'Power', 2, 2, 'no');
INSERT INTO activity_logs VALUES (1, '+1 555 0100 501', 'signed in'), (2, '+1 555 0100 501', 'opened a page'), (3, '+1 555 0100 502', 'signed in');
INSERT INTO vouchers VALUES ('SPRING10', 10);`

func newFair(t *testing.T) *project {
	t.Helper()
	database, _ := newDatabase(t, fairs)
	return newProjectDir(t, database)
}

var style = regexp.MustCompile(`\x1b\[([0-9;]*)m`)

// badStyles finds bold text without a colour, which many themes show in a colour
// of their own, and red outside of STOPPED.
func badStyles(raw string) (problems []string) {
	at := style.FindAllStringSubmatchIndex(raw, -1)
	for _, m := range at {
		codes := strings.Split(raw[m[2]:m[3]], ";")
		coloured := slices.ContainsFunc(codes, func(c string) bool { return len(c) == 2 && (c[0] == '3' || c[0] == '9') && c != "39" })
		rest := raw[m[1]:]
		if slices.Contains(codes, "1") && !coloured {
			problems = append(problems, fmt.Sprintf("bold without a colour: %.40q", rest))
		}
		if (slices.Contains(codes, "31") || slices.Contains(codes, "91")) && !strings.HasPrefix(strings.TrimSpace(rest), "STOPPED") {
			problems = append(problems, fmt.Sprintf("red without a failure: %.40q", rest))
		}
	}
	return problems
}

func TestStyleCheckFindsBold(t *testing.T) {
	if got := badStyles("\x1b[1mTitle\x1b[0m \x1b[1;32mDONE\x1b[0m \x1b[36m24\x1b[0m \x1b[1;31m  STOPPED\x1b[0m \x1b[31mx"); len(got) != 2 {
		t.Errorf("problems: %q", got)
	}
}

func TestOrderByIsNoPerson(t *testing.T) {
	p := newFair(t)
	out := p.run(nil, "relations", "suggest")
	if out.code != cli.ExitOK || strings.Contains(out.stdout+out.stderr, "order_by") {
		t.Errorf("exit code %d:\n%s%s", out.code, out.stdout, out.stderr)
	}
}

func TestRowNotFoundShowsIDs(t *testing.T) {
	p := newFair(t)
	out := p.run(press(), "fairs:99")
	expect(t, out, cli.ExitFailure, "There is no such row in fairs.", "24, 22", "rowpull fairs:24")
	if strings.Contains(out.stderr, "Autumn") {
		t.Errorf("more than ids:\n%s", out.stderr)
	}
	expect(t, p.run(press(), "init", "fairs:99"), cli.ExitFailure, "24, 22", "rowpull init fairs:24")
	expect(t, p.run(press(), "halls:1"), cli.ExitFailure, "The table halls is empty.")
	for _, args := range [][]string{{"fairs:99", "--unsafe-no-mask"}} {
		out = p.run(nil, args...)
		expect(t, out, cli.ExitFailure, "no row in fairs has the given key (id)")
		if strings.Contains(out.stderr, "24") {
			t.Errorf("a pipe got ids:\n%s", out.stderr)
		}
	}
}

// A key that can say something about a person is never listed.
func TestKeysThatAreNotListed(t *testing.T) {
	database, db := newDatabase(t, `CREATE TABLE vouchers (code VARCHAR(20) PRIMARY KEY); CREATE TABLE seats (hall INT, seat INT, PRIMARY KEY (hall, seat));
		CREATE TABLE devices (id BINARY(16) PRIMARY KEY); CREATE TABLE callers (mobile BIGINT PRIMARY KEY); CREATE TABLE badges (id INT PRIMARY KEY)`)
	mustExec(t, db, "INSERT INTO vouchers VALUES ('SPRING7311'); INSERT INTO seats VALUES (7311, 7312); INSERT INTO devices VALUES (REPEAT('7311', 4)); INSERT INTO callers VALUES (7311731173); INSERT INTO badges VALUES (7311)")
	p := newProjectDir(t, database)
	if err := os.WriteFile(filepath.Join(p.dir, config.Name), []byte(`{"version": 1, "tables": {"badges": {"id": "hash"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for table, seed := range map[string]string{"vouchers": "x", "seats": "hall=1,seat=2", "devices": "0x00", "callers": "5", "badges": "5"} {
		for _, args := range []string{table, table + ":" + seed} {
			out := p.run(press(), args)
			query := "select `"
			if table == "devices" {
				query = "select concat('0x', hex(`id`)) as `id` "
			}
			expect(t, out, cli.ExitFailure, query, "from `"+table+"` limit 10;")
			if strings.Contains(out.stderr, "7311") {
				t.Errorf("%s shows a key:\n%s", args, out.stderr)
			}
		}
	}
}

func TestTableNameAlone(t *testing.T) {
	p := newFair(t)
	expect(t, p.run(nil, "fairs"), cli.ExitUsage, "bad seed", "fairs:48213", "On a terminal rowpull offers a list")
	expect(t, p.run(press(), "fars"), cli.ExitFailure, "Did you mean", "fairs", "rowpull fairs")
	expect(t, p.run(nil, "fars:1", "--unsafe-no-mask"), cli.ExitFailure, "Similar tables: fairs")
	const which = "Which id of fairs?"
	expect(t, p.run(press(step{text: which, keys: esc}), "fairs"), cli.ExitFailure, "Cancelled.")
	expect(t, p.run(press(step{text: which, keys: down + enter}, step{text: question, keys: enter}), "fairs"), cli.ExitOK, "DONE", "fairs-22.sql")
	expect(t, p.run(press(step{text: which, keys: enter}, step{text: question, keys: enter}), "fairs"), cli.ExitOK, "fairs-24.sql") // Record 24 has a new table.
	other := newProjectDir(t, p.database)
	expect(t, other.run(press(step{text: which, keys: enter}, step{text: question, keys: enter}), "init", "fairs"), cli.ExitOK, "SAVED", "rowpull fairs:24")
}

func TestSharedValueIsMentioned(t *testing.T) {
	p := newFair(t)
	const text = "1 table shares only the phone"
	out := p.run(answer(enter), "users:1")
	expect(t, out, cli.ExitOK, "not copied: "+text, "Not copied: "+text, "activity_logs")
	out = p.run(press(), "users:1", "--verbose")
	expect(t, out, cli.ExitOK, "activity_logs.mobile_number has the same phone as users.mobile_number")
	expect(t, p.run(nil, "users:1"), cli.ExitOK, "warning: "+text, "activity_logs.mobile_number has the same phone")
	// A parent is only there because the slice needs it, so its log is not missing.
	if out := p.run(nil, "fairs:24"); strings.Contains(out.stderr, "share") {
		t.Errorf("noise about a parent:\n%s", out.stderr)
	}

	// The advice must work, although the parent column is masked and not unique.
	f := p.file()
	f.Relations.ForeignKeys = append(f.Relations.ForeignKeys, relations.ForeignKey{Table: "activity_logs", Columns: []string{"mobile_number"},
		References: relations.Reference{Table: "users", Columns: []string{"mobile_number"}}})
	p.write(f)
	in := press(step{text: question, keys: enter})
	out = p.run(in, "users:1")
	t.Logf("after following the advice:\n%s", out.stderr)
	expect(t, out, cli.ExitOK, "DONE")
	if strings.Contains(out.stderr, text) {
		t.Error("the warning is still there")
	}
	if a, b := p.actions("users")["mobile_number"], p.actions("activity_logs")["mobile_number"]; a != b || a == mask.Keep {
		t.Errorf("linked columns have the masks %q and %q", a, b)
	}
	t.Logf("masks of the link: %s", p.actions("users")["mobile_number"])
	data, err := os.ReadFile(filepath.Join(p.dir, "users-1.sql"))
	if err != nil || !strings.Contains(string(data), "INSERT INTO `activity_logs`") || strings.Contains(string(data), "555 0100") {
		t.Errorf("the log is not there, or holds the phone: %v\n%s", err, data)
	}
}

// Ten tables with an email make one line, and only outside of the slice.
func TestSharedValueIsOneLine(t *testing.T) {
	sql := "CREATE TABLE users (id INT PRIMARY KEY, email VARCHAR(100)); CREATE TABLE shops (id INT PRIMARY KEY, support_email VARCHAR(100)); INSERT INTO users VALUES (1, 'asha@example.test');"
	for i := range 10 {
		sql += fmt.Sprintf("CREATE TABLE list_%d (id INT PRIMARY KEY, email VARCHAR(100));", i)
	}
	database, _ := newDatabase(t, sql)
	out := newProjectDir(t, database).run(answer(enter), "users:1")
	expect(t, out, cli.ExitOK, "Not copied: 10 tables share only the email")
	if n := strings.Count(out.stderr, "list_"); n != 1 {
		t.Errorf("%d tables are named:\n%s", n, out.stderr)
	}
}

func (p *project) write(f *config.File) {
	p.t.Helper()
	data, err := f.Format()
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, config.Name), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *project) actions(table string) map[string]mask.Action {
	p.t.Helper()
	out := map[string]mask.Action{}
	for column, d := range p.file().Policy.Tables[table] {
		out[column] = d.Action
	}
	return out
}

// Enter keeps only what the type limits. Text is kept after a clear choice.
func TestSettings(t *testing.T) {
	text := map[string][]string{"fairs": {"event_type", "theme_color"}, "fair_fields": {"option_name", "required"}}
	for name, tt := range map[string]struct {
		keys  string
		keeps bool
	}{"Enter": {enter, false}, "settings": {down + enter, true}} {
		t.Run(name, func(t *testing.T) {
			p := newFair(t)
			out := p.run(answer(tt.keys), "fairs:24")
			expect(t, out, cli.ExitOK, "Hide personal data, keep 4 app settings", "DONE")
			fairs, fields := p.actions("fairs"), p.actions("fair_fields")
			for table, columns := range text {
				for _, c := range columns {
					if got := p.actions(table)[c]; (got == mask.Keep) != tt.keeps {
						t.Errorf("%s.%s: %s", table, c, got)
					}
				}
			}
			for _, a := range []mask.Action{fairs["status"], fairs["is_mobile_verified"], fields["index_no"], fields["order_by"]} {
				if a != mask.Keep {
					t.Errorf("a setting with a limited type is hidden: %v %v", fairs, fields)
				}
			}
			for _, c := range []string{"title", "event_url", "starts_at"} {
				if fairs[c] == mask.Keep || fairs[c] == "" {
					t.Errorf("%s: %q", c, fairs[c])
				}
			}
			data, err := os.ReadFile(filepath.Join(p.dir, "fairs-24.sql"))
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"fairs.test", "Autumn", "Asha", "555 0100"} {
				if strings.Contains(string(data), secret) {
					t.Errorf("the file shows %q", secret)
				}
			}
			if !strings.Contains(string(data), "https://example.test/") || strings.Contains(string(data), "Stall size") != tt.keeps {
				t.Errorf("unexpected values:\n%s", data)
			}
		})
	}
}

func TestReviewEarlierDecisions(t *testing.T) {
	p := newFair(t)
	expect(t, p.run(answer(enter), "fairs:24"), cli.ExitOK, "Change what is hidden", "rowpull init fairs:24")
	before := p.file()
	const list = "Your decisions so far"
	expect(t, p.run(press(step{text: list, keys: "option_name" + space + "\x03"}), "init", "fairs:24"), cli.ExitFailure, "Cancelled.")
	expect(t, p.run(press(step{text: list, keys: enter}), "init", "fairs:24"), cli.ExitOK, "0 decisions changed")
	if fmt.Sprint(before) != fmt.Sprint(p.file()) && fmt.Sprint(before.Policy.Tables) != fmt.Sprint(p.file().Policy.Tables) {
		t.Error("a decision changed without an answer")
	}
	in := press(step{text: list, keys: "option_name" + space}, step{text: "[x] option_name", keys: enter}, step{text: isRight, keys: enter})
	expect(t, p.run(in, "init", "fairs:24"), cli.ExitOK, "1 decision changed")
	if got := p.actions("fair_fields"); got["option_name"] != mask.Keep || got["required"] == mask.Keep {
		t.Errorf("fields: %v", got)
	}
	// Something personal needs a second answer.
	in = press(step{text: list, keys: "mobile_number" + space}, step{text: "Copy its real values?", keys: "n"}, step{text: "[ ] mobile_number", keys: enter})
	expect(t, p.run(in, "init", "fairs:24"), cli.ExitOK, "0 decisions changed")
	// Hiding works as well.
	in = press(step{text: list, keys: "index_no" + space}, step{text: "[ ] index_no", keys: enter}, step{text: "Hidden from now on (1)", keys: enter})
	expect(t, p.run(in, "init", "fairs:24"), cli.ExitOK, "1 decision changed")
	if got := p.actions("fair_fields")["index_no"]; got == mask.Keep {
		t.Error("index_no is still visible")
	}
	expect(t, p.run(nil, "fairs:24"), cli.ExitOK, "wrote")
}
