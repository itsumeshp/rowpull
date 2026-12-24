package integration

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/relations"
)

// billing has links without a table, dates that belong together, and columns that
// apps cannot use with just any text in them.
const billing = `
CREATE TABLE users (id INT PRIMARY KEY, name VARCHAR(100) NOT NULL, email VARCHAR(100) NOT NULL, dob DATE NOT NULL, birthday DATE NULL,
  born_text VARCHAR(20) NOT NULL, created_at DATETIME NOT NULL);
CREATE TABLE countries (id INT PRIMARY KEY, name VARCHAR(100) NOT NULL, iso_code CHAR(2) NOT NULL, phone_code VARCHAR(8) NOT NULL);
CREATE TABLE invoices (id INT PRIMARY KEY, country_id INT NOT NULL, customer_id INT NULL, order_ref VARCHAR(20) NULL, batch_id INT NULL, stripe_id VARCHAR(40) NULL,
  currency CHAR(3) NOT NULL, issued_on DATE NOT NULL, paid_at DATETIME(3) NOT NULL, seen_at TIMESTAMP NULL, last_ip VARCHAR(45) NOT NULL, raw_ip VARBINARY(16) NOT NULL,
  short_ip BINARY(4) NOT NULL, checksum BINARY(20) NOT NULL, scan BLOB NOT NULL, UNIQUE KEY (last_ip), FOREIGN KEY (country_id) REFERENCES countries (id));
CREATE TABLE activity_log (id INT PRIMARY KEY, invoice_id INT NOT NULL, causer_id INT NULL, created_at TIMESTAMP NOT NULL,
  FOREIGN KEY (invoice_id) REFERENCES invoices (id));`

const billingData = `
INSERT INTO users VALUES (1, 'Asha Example', 'asha@example.test', '1991-02-03', '1991-02-03', '03/02/1991', '2024-01-10 09:00:00'),
  (2, 'Ravi Example', 'ravi@example.test', '1992-03-04', NULL, '04/03/1992', '2024-01-11 09:00:00');
INSERT INTO countries VALUES (1, 'Exampleland', 'EX', '+999');
INSERT INTO invoices VALUES
  (1, 1, 1, 'R-77', 5, 'cus_fake_1', 'INR', '2024-03-01', '2024-03-01 18:30:00.250', '2024-03-02 01:00:00', '203.0.113.9', INET6_ATON('2400:cb00::1'), INET6_ATON('203.0.113.9'), REPEAT(x'AB', 20), x'0102'),
  (2, 1, 1, NULL, NULL, 'cus_fake_1', 'INR', '2024-03-05', '2024-03-06 08:00:00.000', NULL, '2400:cb00::1', INET6_ATON('203.0.113.9'), INET6_ATON('203.0.113.10'), REPEAT(x'CD', 20), x'0304');
INSERT INTO activity_log VALUES (1, 1, 2, '2024-03-01 18:30:01'), (2, 2, NULL, '2024-03-06 08:00:01');`

// copyOf loads a script into an empty database with the same tables.
func copyOf(t *testing.T, script string) *sql.DB {
	t.Helper()
	_, db := newDatabase(t, billing)
	mustExec(t, db, script)
	return db
}

func newBilling(t *testing.T) *project {
	t.Helper()
	database, _ := newDatabase(t, billing+billingData)
	return newProjectDir(t, database)
}

func TestMissedLinksAreReported(t *testing.T) {
	p := newBilling(t)
	const text = "2 columns look like links, but no table fits: invoices.order_ref, invoices.batch_id. Their rows are not here."
	for _, args := range [][]string{{"invoices:1", "--unsafe-no-mask"}, {"invoices:1", "--unsafe-no-mask", "--dry-run"}} {
		out := p.run(nil, args...)
		expect(t, out, cli.ExitOK, "warning: "+text, "invoices(customer_id) -> users(id)", "activity_log(causer_id) -> users(id)", "INCOMPLETE. 2 column(s)")
		if strings.Contains(out.stderr, "stripe_id") {
			t.Errorf("the id of another system is no missing link:\n%s", out.stderr)
		}
	}
	expect(t, p.run(nil, "invoices:1", "--unsafe-no-mask", "--strict-relations"), cli.ExitFailure,
		"2 possible relation(s)", "2 column(s) look like links without a table, nothing was exported")
	if out := p.run(nil, "invoices:2", "--unsafe-no-mask"); out.code != cli.ExitOK || strings.Contains(out.stderr, "no table fits") {
		t.Errorf("there is no value, so nothing is missing:\n%s", out.stderr)
	}

	out := p.run(nil, "init", "invoices:1")
	expect(t, out, cli.ExitOK, "2 columns look like links, but no table fits", "possible relation: invoices(customer_id) -> users(id)")
	f := p.file()
	f.Relations.ForeignKeys = []relations.ForeignKey{
		{Table: "invoices", Columns: []string{"customer_id"}, References: relations.Reference{Table: "users", Columns: []string{"id"}}},
		{Table: "activity_log", Columns: []string{"causer_id"}, References: relations.Reference{Table: "users", Columns: []string{"id"}}}}
	f.Relations.Ignore = []relations.Ignore{{Table: "invoices", Columns: []string{"order_ref"}}}
	p.write(f)
	expect(t, p.run(nil, "invoices:1", "--unsafe-no-mask"), cli.ExitOK, "1 column looks like a link, but no table fits: invoices.batch_id")
	expect(t, p.run(nil, "invoices:1", "--unsafe-no-mask", "--strict-relations"), cli.ExitFailure, "1 column(s) look like links without a table")
	f.Relations.Ignore[0].Columns = append(f.Relations.Ignore[0].Columns, "batch_id")
	p.write(f)
	if out := p.run(nil, "invoices:1", "--unsafe-no-mask", "--strict-relations"); out.code != cli.ExitOK || strings.Contains(out.stderr, "no table fits") {
		t.Errorf("ignored columns must be quiet:\n%s", out.stderr)
	}
}

// Links to people are shown, and followed only after the answer.
func TestMissedLinksOnATerminal(t *testing.T) {
	p := newBilling(t)
	out := p.run(answer(enter), "invoices:1")
	t.Log(out.stderr)
	expect(t, out, cli.ExitOK, "also follows 2 links", "2 columns look like links, but no table fits", "Their rows are not here.", "DONE")
	data, err := os.ReadFile(filepath.Join(p.dir, "invoices-1.sql"))
	if err != nil || strings.Count(string(data), "INSERT INTO `users`") == 0 || strings.Contains(string(data), "Asha") {
		t.Errorf("the users are missing or readable: %v\n%s", err, data)
	}
	// With all decided, init opens the list and has no first screen.
	out = p.run(press(step{text: reviewTitle, keys: enter}), "init", "invoices:1")
	expect(t, out, cli.ExitOK, "SAVED", "2 columns look like links, but no table fits")
}

func TestDatesMoveTogether(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, billing+billingData)
	pol := writeFile(t, "p.json", []byte(`{"version": 1, "columns": {"id": "keep", "created_at": "date_shift"}, "tables": {
		"countries": {"name": "keep", "iso_code": "keep", "phone_code": "keep"}, "activity_log": {"invoice_id": "keep", "causer_id": "keep"},
		"invoices": {"country_id": "keep", "customer_id": "keep", "order_ref": "keep", "batch_id": "keep", "stripe_id": "hash", "currency": "keep", "issued_on": "date_shift",
			"paid_at": "date_shift", "seen_at": {"action": "date_shift", "max_days": 9}, "last_ip": "hash", "raw_ip": "hash", "short_ip": "hash", "checksum": "redact", "scan": "redact"}}}`))
	const query = `SELECT CONCAT_WS(' ', DATEDIFF(i.paid_at, i.issued_on), TIMESTAMPDIFF(MICROSECOND, i.paid_at, a.created_at), TIME(i.paid_at), i.issued_on <= i.paid_at)
		FROM invoices i JOIN activity_log a ON a.invoice_id = i.id`
	dates := func(env map[string]string) string {
		copied := copyOf(t, maskedPull(t, src, env, "invoices:1", "--policy", pol).stdout)
		if got, want := fmt.Sprint(strs(t, copied, query)), fmt.Sprint(strs(t, db, query+" WHERE i.id = 1")); got != want {
			t.Errorf("the distances changed: got %s, want %s", got, want)
		}
		moved := number(t, copied, "SELECT ABS(DATEDIFF(issued_on, '2024-03-01')) FROM invoices")
		if other := number(t, copied, "SELECT ABS(DATEDIFF(seen_at, '2024-03-02')) FROM invoices"); moved < 1 || moved > 180 || other < 1 || other > 9 {
			t.Errorf("moved by %d and %d days", moved, other)
		}
		return fmt.Sprint(strs(t, copied, "SELECT issued_on FROM invoices"))
	}
	first := dates(stableKey)
	if again := dates(stableKey); again != first {
		t.Errorf("one key moved the date to %s and to %s", first, again)
	}
	dates(nil)
}

func TestDefaultsThatAppsCanRead(t *testing.T) {
	p := newBilling(t)
	expect(t, p.run(answer(enter), "invoices:1"), cli.ExitOK, "DONE")
	users, invoices, countries := p.file().Policy.Tables["users"], p.actions("invoices"), p.actions("countries")
	fixed := mask.Decision{Action: mask.Fixed, Value: "2000-01-01"}
	if users["dob"] != fixed || users["birthday"].Action != mask.Null || users["born_text"].Action != mask.Redact {
		t.Errorf("dates of birth: %+v", users)
	}
	want := map[string]mask.Action{"currency": mask.Keep, "last_ip": mask.IP, "raw_ip": mask.IP, "short_ip": mask.IP, "checksum": mask.Hash, "scan": mask.Redact}
	for column, action := range want {
		if invoices[column] != action {
			t.Errorf("invoices.%s: %s, want %s", column, invoices[column], action)
		}
	}
	for _, column := range []string{"name", "iso_code", "phone_code"} {
		if countries[column] != mask.Keep {
			t.Errorf("countries.%s: %s", column, countries[column])
		}
	}
	data, err := os.ReadFile(filepath.Join(p.dir, "invoices-1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db := copyOf(t, string(data))
	for _, query := range []string{
		"SELECT COUNT(*) FROM invoices WHERE INET_ATON(last_ip) >= INET_ATON('240.0.0.0')",
		"SELECT COUNT(*) FROM invoices WHERE INET6_NTOA(raw_ip) LIKE '2001:db8:%'",
		"SELECT COUNT(*) FROM invoices WHERE INET_ATON(INET6_NTOA(short_ip)) >= INET_ATON('240.0.0.0')",
		"SELECT COUNT(*) FROM invoices WHERE checksum NOT IN (REPEAT(x'AB', 20), REPEAT(x'00', 20)) AND scan = ''",
		"SELECT COUNT(*) FROM invoices i JOIN countries c ON c.id = i.country_id WHERE i.currency = 'INR' AND c.name = 'Exampleland'",
	} {
		if number(t, db, query) != 1 {
			t.Errorf("not as expected: %s", query)
		}
	}
	if number(t, db, "SELECT COUNT(*) FROM users WHERE dob = '2000-01-01' AND birthday IS NULL") == 0 {
		t.Error("a date of birth is not hidden")
	}

	// "Real dates" never means dates of birth.
	p = newBilling(t)
	expect(t, p.run(answer(down+enter), "invoices:1"), cli.ExitOK, "keep real dates", "DONE")
	if users := p.file().Policy.Tables["users"]; p.file().Policy.Columns["created_at"].Action != mask.Keep || !users["dob"].Masks() || !users["birthday"].Masks() || !users["born_text"].Masks() {
		t.Errorf("got %+v", users)
	}
}

// movedBirths is a file from before the change, with dates of birth that are only moved.
func movedBirths(t *testing.T) *project {
	t.Helper()
	p := newBilling(t)
	expect(t, p.run(answer(enter), "invoices:1"), cli.ExitOK, "DONE")
	f := p.file()
	moved := mask.Decision{Action: mask.DateShift, MaxDays: 180}
	delete(f.Policy.Tables["users"], "birthday")
	f.Policy.Columns["birthday"] = moved
	f.Policy.Tables["users"]["dob"] = moved
	f.Policy.Tables["invoices"]["last_ip"] = mask.Decision{Action: mask.Hash}
	p.write(f)
	return p
}

func TestOldBirthDates(t *testing.T) {
	p := movedBirths(t)
	path := filepath.Join(p.dir, config.Name)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const text = "2 dates of birth are moved, not hidden: users.dob, users.birthday."
	expect(t, p.run(nil, "invoices:1"), cli.ExitOK, "warning: "+text, "rowpull init invoices:1")
	expect(t, p.run(press(), "invoices:1"), cli.ExitOK, "2 dates of birth are moved", "DONE")
	expect(t, p.run(nil, "init", "invoices:1"), cli.ExitOK, "warning: "+text)
	expect(t, p.run(nil, "policy", "check"), cli.ExitOK, "warning: users.dob is a date of birth and only moved", "warning: users.birthday is")
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("the file changed without a question")
	}

	const ask = "Hide them completely?"
	steps := func(first string) *user {
		return press(step{text: ask, keys: first}, step{text: reviewTitle, keys: enter})
	}
	expect(t, p.run(press(step{text: ask, keys: enter}, step{text: reviewTitle, keys: esc}), "init", "invoices:1"), cli.ExitFailure, "Cancelled.")
	expect(t, p.run(steps(down+enter), "init", "invoices:1"), cli.ExitOK, "0 decisions changed")
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("the file changed after a cancel or a no")
	}
	out := p.run(steps(enter), "init", "invoices:1")
	t.Log(out.stderr)
	expect(t, out, cli.ExitOK, "2 decisions changed")
	f := p.file()
	if f.Policy.Tables["users"]["dob"].Action != mask.Fixed || f.Policy.Columns["birthday"].Action != mask.Null || f.Policy.Tables["invoices"]["last_ip"].Action != mask.Hash {
		t.Errorf("got %+v, %+v", f.Policy.Tables, f.Policy.Columns)
	}
	if out := p.run(nil, "invoices:1"); out.code != cli.ExitOK || strings.Contains(out.stderr, "birth") {
		t.Errorf("still warns:\n%s", out.stderr)
	}
}

// Many addresses in a column that is too short for IPv6 become equal. That stops the
// export instead of making a file that cannot be loaded.
func TestEqualFakeAddressesInAUniqueColumn(t *testing.T) {
	needMySQL(t)
	src, _ := newDatabase(t, `CREATE TABLE shops (id INT PRIMARY KEY); INSERT INTO shops VALUES (1);
		CREATE TABLE visits (id INT PRIMARY KEY, shop_id INT NOT NULL, ip VARCHAR(15) NOT NULL, UNIQUE KEY only_once (ip), FOREIGN KEY (shop_id) REFERENCES shops (id));
		SET SESSION cte_max_recursion_depth = 5000;
		INSERT INTO visits WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3000) SELECT i, 1, CONCAT('2400::', HEX(i)) FROM n`)
	pol := writeFile(t, "p.json", []byte(`{"version": 1, "tables": {"shops": {"id": "keep"}, "visits": {"id": "keep", "shop_id": "keep", "ip": "ip"}}}`))
	out := command(t, src, nil, "shops:1", "--max-children", "5000", "--policy", pol)
	expect(t, out, cli.ExitFailure, "only_once", "nothing was exported")
	if out.stdout != "" {
		t.Error("something was written")
	}
}

func TestBinaryKeyHints(t *testing.T) {
	database, _ := newDatabase(t, `CREATE TABLE devices (id BINARY(16) PRIMARY KEY, label VARCHAR(20));
		CREATE TABLE parts (device BINARY(2), no INT, PRIMARY KEY (device, no)); INSERT INTO parts VALUES (x'CAFE', 1);
		INSERT INTO devices VALUES (x'0190a5b27c3d7e4f8a1b2c3d4e5f6071', 'one')`)
	p := newProjectDir(t, database)
	const id, plain = "0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6071", "0190a5b27c3d7e4f8a1b2c3d4e5f6071"
	for _, given := range []string{id, plain} {
		out := p.run(press(), "devices:"+given)
		expect(t, out, cli.ExitFailure, "There is no such row in devices.", "0x in front", "rowpull devices:0x"+plain)
		expect(t, p.run(nil, "devices:"+given, "--unsafe-no-mask"), cli.ExitFailure, "devices:0x"+plain)
	}
	expect(t, p.run(press(), "init", "devices:"+id), cli.ExitFailure, "rowpull init devices:0x"+plain)
	expect(t, p.run(nil, "devices:0x"+plain, "--unsafe-no-mask"), cli.ExitOK)
	expect(t, p.run(press(), "parts:device=cafe,no=1"), cli.ExitFailure, "rowpull parts:device=0xcafe,no=1")
	for _, given := range []string{"nonsense", "cafe"} { // No hex, or too short for the key.
		out := p.run(press(), "devices:"+given)
		expect(t, out, cli.ExitFailure, "select concat('0x', hex(`id`)) as `id` from `devices` limit 10;")
		if strings.Contains(out.stderr, "0x"+given) {
			t.Errorf("a command that cannot work:\n%s", out.stderr)
		}
	}
	expect(t, p.run(press(), "parts:device=zz,no=1"), cli.ExitFailure, "select concat('0x', hex(`device`)) as `device`, `no` from `parts` limit 10;")
}

// Enter hides phone numbers and addresses also if their columns have joined or numbered
// names, and rows that such a column links stay linked.
func TestJoinedAndNumberedNamesAreHidden(t *testing.T) {
	needMySQL(t)
	name, _ := newDatabase(t, `
		CREATE TABLE subscribers (email_id VARCHAR(190) PRIMARY KEY, plan INT NOT NULL);
		CREATE TABLE orders (id INT PRIMARY KEY, email_id VARCHAR(190) NOT NULL, phone1 BIGINT NOT NULL, mobileno BIGINT NOT NULL, phonenumber VARCHAR(20) NOT NULL,
			total DECIMAL(10,2) NOT NULL, quantity2 INT NOT NULL, FOREIGN KEY (email_id) REFERENCES subscribers (email_id));
		INSERT INTO subscribers VALUES ('ap.1991@example.test', 3);
		INSERT INTO orders VALUES (48213, 'ap.1991@example.test', 919812345670, 919812345671, '+1 555 0100 501', 120.43, 77);`)
	p := newProjectDir(t, name)
	expect(t, p.run(answer(enter), "orders:48213"), cli.ExitOK, "DONE")
	data, err := os.ReadFile(filepath.Join(p.dir, "orders-48213.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sql := string(data)
	for _, original := range []string{"ap.1991", "9198123456", "0100 501"} {
		if strings.Contains(sql, original) {
			t.Errorf("the copy holds %s:\n%s", original, sql)
		}
	}
	for _, visible := range []string{"48213", "120.43", "77"} {
		if !strings.Contains(sql, visible) {
			t.Errorf("the copy lost %s:\n%s", visible, sql)
		}
	}
	emails := regexp.MustCompile(`u\w+@example\.test`).FindAllString(sql, -1)
	if len(emails) != 2 || emails[0] != emails[1] {
		t.Errorf("the order and its subscriber are not linked: %v", emails)
	}
}
