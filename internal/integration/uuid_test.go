package integration

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
)

const uuidSchema = `
CREATE TABLE teams (uuid BINARY(16) PRIMARY KEY);
CREATE TABLE people (uuid CHAR(36) COLLATE utf8mb4_0900_ai_ci PRIMARY KEY, team_uuid BINARY(16) NOT NULL,
	FOREIGN KEY (team_uuid) REFERENCES teams (uuid));
CREATE TABLE posts (id INT PRIMARY KEY, uuid CHAR(36) CHARACTER SET ascii COLLATE ascii_bin UNIQUE, person_uuid CHAR(36) COLLATE utf8mb4_0900_ai_ci,
	CHECK (IS_UUID(uuid)), FOREIGN KEY (person_uuid) REFERENCES people (uuid));
CREATE TABLE marks (id INT PRIMARY KEY, uuid CHAR(32), person_ref VARCHAR(50) COLLATE utf8mb4_0900_ai_ci);`

const uuidData = `
INSERT INTO teams VALUES (x'AAAA0000000070008000000000000001');
INSERT INTO people VALUES ('bbbb0000-0000-7000-8000-000000000001', x'AAAA0000000070008000000000000001'),
	('bbbb-broken-key', x'AAAA0000000070008000000000000001');
INSERT INTO posts VALUES (1, 'cccc0000-0000-7000-8000-000000000001', 'BBBB0000-0000-7000-8000-000000000001'),
	(2, 'CCCC0000-0000-7000-8000-000000000002', 'bbbb0000-0000-7000-8000-000000000001'),
	(3, NULL, 'BBBB-Broken-Key'), (4, NULL, NULL);
INSERT INTO marks VALUES (1, 'dddd0000000070008000000000000001', 'BBBB0000-0000-7000-8000-000000000001'),
	(2, '', 'bbbb0000-0000-7000-8000-000000000001'), (3, 'dddd is broken', 'BBBB-BROKEN-KEY');`

const uuidRelations = `{"foreign_keys": [
	{"table": "marks", "columns": ["person_ref"], "references": {"table": "people", "columns": ["uuid"]}}]}`

func TestMaskedUUIDs(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, uuidSchema)
	mustExec(t, db, uuidData)
	relPath := writeFile(t, "r.json", []byte(uuidRelations))
	// One rule covers every uuid column. Columns that refer to one need the same.
	pol := func(ref string) string {
		return writeFile(t, "p.json", []byte(fmt.Sprintf(`{"version": 1, "columns": {"uuid": "uuid", "id": "keep"}, "tables": {
			"teams": {}, "people": {"team_uuid": "uuid"}, "posts": {"person_uuid": %q}, "marks": {"person_ref": "uuid"}}}`, ref)))
	}
	seed := "teams:0xAAAA0000000070008000000000000001"
	if out := command(t, src, stableKey, seed, "--relations", relPath, "--policy", pol("keep")); out.code != cli.ExitFailure || out.stdout != "" ||
		!strings.Contains(out.stderr, "related columns need the same decision") {
		t.Fatalf("a rule on one side only must be refused: %d\n%s", out.code, out.stderr)
	}

	out := maskedPull(t, src, stableKey, seed, "--relations", relPath, "--policy", pol("uuid"))
	name, target := newDatabase(t, uuidSchema)
	mustExec(t, target, out.stdout)
	if got, want := counts(t, target, name), map[string]int{"teams": 1, "people": 2, "posts": 3, "marks": 3}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	assertNoOrphans(t, target, orphanQuery("marks", "people", "p.uuid = c.person_ref", "TRUE"))
	for _, column := range []string{"teams.BIN_TO_UUID(uuid)", "people.uuid", "people.BIN_TO_UUID(team_uuid)", "posts.uuid", "posts.person_uuid", "marks.uuid", "marks.person_ref"} {
		table, expr, _ := strings.Cut(column, ".")
		for _, v := range strs(t, target, "SELECT "+expr+" FROM "+table) {
			if v == "" && column == "marks.uuid" {
				continue // Empty text stays empty.
			}
			plain := strings.ReplaceAll(v, "-", "")
			if number(t, target, "SELECT IS_UUID('"+v+"')") != 1 || plain[12] != '4' || !strings.Contains("89abAB", plain[16:17]) {
				t.Errorf("%s: %q is not a valid UUID of version 4", column, v)
			}
		}
	}
	for query, want := range map[string]int{
		"SELECT COUNT(*) FROM marks WHERE uuid = ''":                                          1,
		"SELECT COUNT(*) FROM posts WHERE uuid IS NULL":                                       1,
		"SELECT COUNT(DISTINCT person_uuid) FROM posts":                                       2,
		"SELECT COUNT(*) FROM posts WHERE id = 1 AND BINARY person_uuid = UPPER(person_uuid)": 1,
		"SELECT COUNT(*) FROM posts WHERE id = 2 AND BINARY uuid = UPPER(uuid)":               1,
		"SELECT COUNT(*) FROM marks WHERE uuid LIKE '%-%'":                                    0,
	} {
		if got := number(t, target, query); got != want {
			t.Errorf("%s: got %d, want %d", query, got, want)
		}
	}
	low := strings.ToLower(out.stdout + out.stderr)
	for _, secret := range []string{"aaaa0000", "bbbb0000", "cccc0000", "dddd0000", "broken"} {
		if strings.Contains(low, secret) {
			t.Errorf("%q leaks", secret)
		}
	}
	if again := maskedPull(t, src, stableKey, seed, "--relations", relPath, "--policy", pol("uuid")); again.stdout != out.stdout {
		t.Error("a second run with the same key differs")
	}
}

func TestUUIDSuggestionAndOldPolicy(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, "CREATE TABLE notes (id INT PRIMARY KEY, uuid CHAR(36), guid BINARY(16), ulid CHAR(26));")
	mustExec(t, db, "INSERT INTO notes VALUES (1, 'cccc0000-0000-7000-8000-000000000001', x'AAAA0000000070008000000000000001', '01ARZ3NDEKTSV4RRFFQ69G5FAV')")
	path := filepath.Join(t.TempDir(), "policy.json")
	out := command(t, src, nil, "policy", "init", "--policy", path)
	for _, want := range []string{"notes.uuid: uuid", "notes.guid: uuid", "notes.ulid: hash"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("no %q in:\n%s", want, out.stdout)
		}
	}
	old := []byte(`{"version": 1, "tables": {"notes": {"id": "keep", "uuid": "hash", "guid": "hash", "ulid": "hash"}}}`)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := command(t, src, nil, "policy", "init", "--policy", path); out.code != cli.ExitOK || strings.Contains(out.stdout, "added") {
		t.Errorf("init touched an old policy: %d\n%s", out.code, out.stdout)
	}
	if now, err := os.ReadFile(path); err != nil || string(now) != string(old) {
		t.Errorf("the file changed: %v", err)
	}
	name, target := newDatabase(t, "CREATE TABLE notes (id INT PRIMARY KEY, uuid CHAR(36), guid BINARY(16), ulid CHAR(26));")
	mustExec(t, target, maskedPull(t, src, stableKey, "notes:1", "--policy", path).stdout)
	if got := number(t, target, "SELECT uuid REGEXP '^[a-z2-7]{26}$' FROM "+name+".notes"); got != 1 {
		t.Error("hash no longer gives what it gave before")
	}
}
