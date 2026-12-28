package integration

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// newShop has a rowpull.json that is complete until the database changes.
func newShop(t *testing.T) (*project, *sql.DB) {
	t.Helper()
	needMySQL(t)
	name, db := newDatabase(t, `
		CREATE TABLE logins (login VARCHAR(100) PRIMARY KEY);
		CREATE TABLE orders (id INT PRIMARY KEY, total INT NOT NULL, note VARCHAR(100));
		CREATE TABLE coupons (id INT PRIMARY KEY, percent INT NOT NULL);
		INSERT INTO logins VALUES ('ap.1991');
		INSERT INTO orders VALUES (48213, 120, 'ring twice');
		INSERT INTO coupons VALUES (7, 15);`)
	p := newProjectDir(t, name)
	p.put(`{"version": 1, "databases": ["` + name + `"], "tables": {
		"coupons": {"id": "keep", "percent": "keep"},
		"logins": {"login": "hash"},
		"orders": {"id": "keep", "total": "keep", "note": "redact"}}}`)
	p.write(p.file()) // In the format of rowpull, so that every other change shows.
	return p, db
}

// additions are changes to the database that leave nothing to ask.
var additions = []struct {
	name, ddl string
	table     string
	want      map[string]mask.Action
	says      []string
}{
	{"number", "ALTER TABLE orders ADD COLUMN loyalty_points INT NOT NULL DEFAULT 61", "orders",
		map[string]mask.Action{"loyalty_points": mask.Keep, "note": mask.Redact},
		[]string{"1 new column is copied with its real values:", "orders.loyalty_points"}},
	{"fixed list", "ALTER TABLE orders ADD COLUMN stage ENUM('open', 'paid') NOT NULL DEFAULT 'paid'", "orders",
		map[string]mask.Action{"stage": mask.Keep},
		[]string{"1 new column is copied with its real values:", "orders.stage"}},
	{"join table", `CREATE TABLE coupon_order (order_id INT NOT NULL, coupon_id INT NOT NULL, PRIMARY KEY (order_id, coupon_id),
			FOREIGN KEY (order_id) REFERENCES orders (id), FOREIGN KEY (coupon_id) REFERENCES coupons (id));
		INSERT INTO coupon_order VALUES (48213, 7)`, "coupon_order",
		map[string]mask.Action{"order_id": mask.Keep, "coupon_id": mask.Keep},
		[]string{"2 new columns are copied with their real values:", "coupon_order.order_id", "coupon_order.coupon_id"}},
	{"link to a hidden key", `ALTER TABLE orders ADD COLUMN opened_by VARCHAR(100), ADD FOREIGN KEY (opened_by) REFERENCES logins (login);
		UPDATE orders SET opened_by = 'ap.1991'`, "orders",
		map[string]mask.Action{"opened_by": mask.Hash},
		[]string{"1 new column is hidden, because of an earlier decision:", "orders.opened_by"}},
}

func TestAddedColumnDoesNotBlockForever(t *testing.T) {
	for _, a := range additions {
		t.Run(a.name, func(t *testing.T) {
			p, db := newShop(t)
			expect(t, p.quiet(nil, "orders:48213"), cli.ExitOK, "wrote")
			mustExec(t, db, a.ddl)
			before := p.text()

			// Without a terminal, and in a dry run, nobody sees it, so nothing is decided.
			expect(t, p.quiet(nil, "orders:48213"), cli.ExitFailure, "nothing was exported", a.table)
			expect(t, p.quiet(press(), "orders:48213", "--dry-run"), cli.ExitFailure, "Some columns have no decision yet.")
			if p.text() != before {
				t.Fatalf("the file changed:\n%s", p.text())
			}

			out := p.quiet(press(), "orders:48213")
			t.Log(out.stderr)
			expect(t, out, cli.ExitOK, append(a.says, "Saved in rowpull.json.", "DONE")...)
			if strings.Contains(out.stderr, "Your choices") {
				t.Errorf("nobody has chosen anything:\n%s", out.stderr)
			}
			check(t, p, a.table, a.want)
			after := p.text()
			out = p.quiet(press(), "orders:48213")
			expect(t, out, cli.ExitOK, "DONE")
			if strings.Contains(out.stderr, "new column") || p.text() != after {
				t.Errorf("it is not new any more:\n%s", out.stderr)
			}
			expect(t, p.quiet(nil, "orders:48213"), cli.ExitOK, "wrote")
			expect(t, p.quiet(nil, "policy", "check"), cli.ExitOK)
		})
	}
}

func check(t *testing.T, p *project, table string, want map[string]mask.Action) {
	t.Helper()
	got := p.actions(table)
	for column, action := range want {
		if got[column] != action {
			t.Errorf("%s.%s: got %q, want %q", table, column, got[column], action)
		}
	}
}

func TestInitSavesAddedColumns(t *testing.T) {
	for _, a := range additions {
		t.Run(a.name, func(t *testing.T) {
			p, db := newShop(t)
			mustExec(t, db, a.ddl)
			before := p.text()
			expect(t, p.quiet(press(step{text: reviewTitle, keys: esc}), "init", "orders:48213"), cli.ExitFailure, "Cancelled.")
			if p.text() != before {
				t.Fatalf("the file changed after a cancel:\n%s", p.text())
			}
			out := p.quiet(press(step{text: reviewTitle, keys: enter}), "init", "orders:48213")
			t.Log(out.stderr)
			expect(t, out, cli.ExitOK, append(a.says, "SAVED", "added, 0 decisions changed")...)
			check(t, p, a.table, a.want)
			expect(t, p.quiet(nil, "orders:48213"), cli.ExitOK, "wrote")
		})
	}
	t.Run("hidden in the list", func(t *testing.T) {
		p, db := newShop(t)
		mustExec(t, db, additions[0].ddl)
		in := press(step{text: reviewTitle, keys: "loyalty" + space}, step{text: "[ ] loyalty_points", keys: enter}, step{text: "Hidden from now on (1)", keys: enter})
		expect(t, p.quiet(in, "init", "orders:48213"), cli.ExitOK, "SAVED", "1 decision added, 1 decision changed")
		if d := p.file().Policy.Tables["orders"]["loyalty_points"]; !d.Masks() {
			t.Errorf("got %+v", d)
		}
	})
	t.Run("nothing new", func(t *testing.T) {
		p, _ := newShop(t)
		before := strings.Replace(p.text(), `"id": "keep"`, `"id":   "keep"`, 1)
		p.put(before)
		out := p.quiet(press(step{text: reviewTitle, keys: enter}), "init", "orders:48213")
		expect(t, out, cli.ExitOK, "SAVED", "   0 decisions changed")
		if p.text() != before {
			t.Errorf("the file changed:\n%s", p.text())
		}
	})
}

// A column that looks personal or unclear is never settled without a question.
func TestAddedPersonalColumnIsAsked(t *testing.T) {
	for column, typ := range map[string]string{
		"phone2": "BIGINT NOT NULL DEFAULT 919812345670", "contact": "BIGINT NOT NULL DEFAULT 919812345670", "salary": "INT NOT NULL DEFAULT 91981234",
		"gender": "ENUM('f', 'm') NULL", "remark": "VARCHAR(100) NOT NULL DEFAULT 'ap.1991'", "birth_year": "INT NULL", "age": "INT NULL",
	} {
		for _, first := range []string{"", "loyalty_points INT NOT NULL DEFAULT 61, ADD COLUMN "} {
			t.Run(column+" "+strings.Fields(first + "alone")[0], func(t *testing.T) {
				p, db := newShop(t)
				mustExec(t, db, "ALTER TABLE orders ADD COLUMN "+first+column+" "+typ)
				before := p.text()
				for _, command := range [][]string{{"orders:48213"}, {"init", "orders:48213"}} {
					expect(t, p.quiet(answer(esc), command...), cli.ExitFailure, "New columns that nobody has decided about", "orders."+column, "Cancelled.")
					if p.text() != before || p.has("orders-48213.sql") {
						t.Fatalf("something was written:\n%s", p.text())
					}
				}
			})
		}
	}
}

// Somebody decided to show the logins. A new column that is linked to them has a login as
// well, and nobody has seen that one yet.
func TestAddedLinkToAShownLogin(t *testing.T) {
	setup := func(t *testing.T) *project {
		p, db := newShop(t)
		p.put(strings.Replace(p.text(), `"login": "hash"`, `"login": `+shownKeep, 1))
		mustExec(t, db, "ALTER TABLE orders ADD COLUMN login VARCHAR(100), ADD FOREIGN KEY (login) REFERENCES logins (login); UPDATE orders SET login = 'ap.1991'")
		return p
	}
	for _, command := range [][]string{{"orders:48213"}, {"init", "orders:48213"}} {
		t.Run(command[0], func(t *testing.T) {
			p := setup(t)
			before := p.text()
			var list []step
			if command[0] == "init" {
				list = []step{{text: reviewTitle, keys: enter}}
			}
			expect(t, p.quiet(press(step{text: "Hide it?", keys: esc}), command...), cli.ExitFailure, "orders.login", "Cancelled.")
			if p.text() != before || p.has("orders-48213.sql") {
				t.Fatalf("something was written:\n%s", p.text())
			}
			expect(t, p.quiet(press(append([]step{{text: "Hide it?", keys: enter}}, list...)...), command...), cli.ExitOK, "Hiding also changes what is linked to them: logins.login.")
			if a, b := p.actions("logins")["login"], p.actions("orders")["login"]; a != mask.Hash || b != mask.Hash {
				t.Errorf("got %s and %s", a, b)
			}
			p.put(before)
			if err := os.RemoveAll(filepath.Join(p.dir, "orders-48213.sql")); err != nil {
				t.Fatal(err)
			}
			expect(t, p.quiet(press(append([]step{{text: "Hide it?", keys: down + enter}}, list...)...), command...), cli.ExitOK)
			if d := p.file().Policy.Tables["orders"]["login"]; d.Action != mask.Keep || !d.Personal {
				t.Errorf("got %+v", d)
			}
			if out := p.run(nil, "orders:48213"); out.code != cli.ExitOK || strings.Contains(out.stderr, "looks personal") {
				t.Errorf("exit %d\n%s", out.code, out.stderr)
			}
		})
	}
}

// The database of the file is added by the same save.
func TestAddedColumnInAFileWithoutADatabase(t *testing.T) {
	p, db := newShop(t)
	mustExec(t, db, additions[0].ddl)
	f := p.file()
	f.Databases = nil
	p.write(f)
	p.asks = true
	expect(t, p.quiet(press(), "orders:48213"), cli.ExitOK, "orders.loyalty_points", "DONE")
	if f := p.file(); len(f.Databases) != 1 || !p.has(config.Name) {
		t.Errorf("databases: %v", f.Databases)
	}
	check(t, p, "orders", additions[0].want)
}

// With a real question, the new link to a shown login still gets its own.
func TestAddedLinkBesideAQuestion(t *testing.T) {
	p, db := newShop(t)
	p.put(strings.Replace(p.text(), `"login": "hash"`, `"login": `+shownKeep, 1))
	mustExec(t, db, `ALTER TABLE orders ADD COLUMN remark VARCHAR(100), ADD COLUMN login VARCHAR(100), ADD FOREIGN KEY (login) REFERENCES logins (login)`)
	before := p.text()
	hide := step{text: question, keys: enter}
	expect(t, p.quiet(press(hide, step{text: "Hide it?", keys: esc}), "orders:48213"), cli.ExitFailure, "orders.login", "Cancelled.")
	if p.text() != before {
		t.Fatalf("the file changed after a cancel:\n%s", p.text())
	}
	expect(t, p.quiet(press(hide, step{text: "Hide it?", keys: enter}), "orders:48213"), cli.ExitOK, "DONE", "Your choices are saved")
	check(t, p, "orders", map[string]mask.Action{"login": mask.Hash, "remark": mask.Redact})
}

// What is unclear in another table waits until a record leads there.
func TestAddedColumnElsewhereStaysOpen(t *testing.T) {
	p, db := newShop(t)
	mustExec(t, db, additions[0].ddl+"; ALTER TABLE coupons ADD COLUMN age INT")
	expect(t, p.quiet(press(), "orders:48213"), cli.ExitOK, "orders.loyalty_points", "DONE")
	check(t, p, "coupons", map[string]mask.Action{"age": mask.Review})
	expect(t, p.quiet(nil, "coupons:7"), cli.ExitFailure, "coupons.age", "nothing was exported")
	expect(t, p.quiet(nil, "policy", "check"), cli.ExitFailure, "coupons.age")
}

func TestManyAddedColumns(t *testing.T) {
	p, db := newShop(t)
	var add []string
	for i := range 12 {
		add = append(add, fmt.Sprintf("ADD COLUMN points_%c INT", 'a'+i))
	}
	mustExec(t, db, "ALTER TABLE orders "+strings.Join(add, ", "))
	out := p.quiet(press(), "orders:48213")
	expect(t, out, cli.ExitOK, "12 new columns are copied with their real values:", "orders.points_j", "+ 2 more columns", "DONE")
	if strings.Contains(out.stderr, "orders.points_k") {
		t.Errorf("too long:\n%s", out.stderr)
	}
}

func TestAddedColumnNamedBesideQuestion(t *testing.T) {
	for _, command := range [][]string{{"orders:48213"}, {"init", "orders:48213"}} {
		t.Run(command[0], func(t *testing.T) {
			p, db := newShop(t)
			mustExec(t, db, "ALTER TABLE orders ADD COLUMN loyalty_points INT NOT NULL DEFAULT 61, ADD COLUMN remark VARCHAR(100) NOT NULL DEFAULT 'ap.1991'")
			want := []string{"1 new column is copied with its real values:", "orders.loyalty_points"}
			if command[0] == "init" {
				want = append(want, "SAVED", "1 decision added")
			} else {
				want = append(want, "DONE")
			}
			expect(t, p.quiet(answer(enter), command...), cli.ExitOK, want...)
			check(t, p, "orders", map[string]mask.Action{"loyalty_points": mask.Keep, "remark": mask.Redact})
		})
	}
}

func TestInitAddedLinkAndReviewBack(t *testing.T) {
	p, db := newShop(t)
	p.put(strings.Replace(p.text(), `"login": "hash"`, `"login": `+shownKeep, 1))
	mustExec(t, db, "ALTER TABLE orders ADD COLUMN login VARCHAR(100), ADD FOREIGN KEY (login) REFERENCES logins (login); UPDATE orders SET login = 'ap.1991'")
	in := press(
		step{text: "Hide it?", keys: enter},
		step{text: reviewTitle, keys: "login" + space},
		step{text: "Copy its real values?", keys: "y"},
		step{text: "[x] login", keys: enter},
		step{text: "Real values that look personal (2)", keys: enter},
	)
	expect(t, p.quiet(in, "init", "orders:48213"), cli.ExitOK, "SAVED", "1 decision added, 1 decision changed")
	if d := p.file().Policy.Tables["logins"]["login"]; d.Action != mask.Keep || !d.Personal {
		t.Errorf("logins.login = %+v", d)
	}
	if d := p.file().Policy.Tables["orders"]["login"]; d.Action != mask.Keep || !d.Personal {
		t.Errorf("orders.login = %+v", d)
	}
}
