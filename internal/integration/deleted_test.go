package integration

import (
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/mask"
)

// Apps with soft deletes hide a record whose deleted_at is set.
func TestDeletedRecord(t *testing.T) {
	const ddl = `CREATE TABLE stalls (id INT PRIMARY KEY, next_id INT NULL, deleted_at TIMESTAMP NULL, CONSTRAINT stalls_next FOREIGN KEY (next_id) REFERENCES stalls (id));
INSERT INTO stalls VALUES (1, NULL, '2024-05-10 11:00:00'), (2, 1, NULL), (3, NULL, NULL), (4, 1, '2024-05-11 11:00:00')`
	const warning = "This record is marked as deleted: stalls.deleted_at is set."
	database, _ := newDatabase(t, ddl)
	p := newProjectDir(t, database)
	expect(t, p.run(answer(enter), "stalls:1"), cli.ExitOK, "DONE", warning)
	expect(t, p.run(nil, "stalls:1"), cli.ExitOK, "warning: "+warning)
	expect(t, p.run(nil, "stalls:4"), cli.ExitOK, "warning: "+warning)
	expect(t, p.run(nil, "stalls:1", "--dry-run"), cli.ExitOK, warning)
	for _, seed := range []string{"stalls:2", "stalls:3"} { // 2 only leads to a deleted one.
		if out := p.run(nil, seed); out.code != cli.ExitOK || strings.Contains(out.stderr, "marked as deleted") {
			t.Errorf("%s: %s", seed, out.stderr)
		}
	}

	target, _ := newDatabase(t, strings.Split(ddl, ";")[0])
	p.env["ROWPULL_LOCAL_DSN"] = dsn("root", "rowpull_throwaway", target)
	out := p.run(press(step{text: "Write into", keys: enter}), "stalls:1", "--load", sameServer)
	before, _, _ := strings.Cut(out.stderr, "Write into")
	if !strings.Contains(before, warning) {
		t.Errorf("no warning before the question:\n%s", out.stderr)
	}

	f := p.file()
	f.Policy.Tables["stalls"]["deleted_at"] = mask.Decision{Action: mask.Null}
	p.write(f)
	if out := p.run(nil, "stalls:1"); out.code != cli.ExitOK || strings.Contains(out.stderr, "marked as deleted") {
		t.Errorf("the copy is not deleted: %s", out.stderr)
	}
}
