package integration

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsumeshp/rowpull/internal/cli"
)

const leftoverSchema = `
CREATE TABLE customers (id INT PRIMARY KEY, name VARCHAR(80), email VARCHAR(80), phone VARCHAR(20), uuid CHAR(36), city VARCHAR(40),
	status VARCHAR(20), born_on DATE);
CREATE TABLE leads (id INT PRIMARY KEY, customer_id INT, full_title VARCHAR(80), city VARCHAR(40), status VARCHAR(20), seen_on DATE,
	FOREIGN KEY (customer_id) REFERENCES customers (id));
CREATE TABLE charges (id INT PRIMARY KEY, customer_id INT, response JSON, FOREIGN KEY (customer_id) REFERENCES customers (id));
CREATE TABLE messages (id INT PRIMARY KEY, customer_id INT, receiver VARCHAR(30), FOREIGN KEY (customer_id) REFERENCES customers (id));
CREATE TABLE pictures (id INT PRIMARY KEY, customer_id INT, path VARCHAR(120), FOREIGN KEY (customer_id) REFERENCES customers (id));`

// Customer 1 has a copy of every value somewhere. Customer 2 shares only short
// and common values with other columns.
const leftoverData = `
INSERT INTO customers VALUES
	(1, 'Zelda Quimby', 'zelda@corp.test', '9876501234', '0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6071', 'New Delhi', 'active', '1990-05-12'),
	(2, 'Al', 'al@corp.test', '9876509999', '0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6072', 'New Delhi', 'active', '1990-05-12');
INSERT INTO leads VALUES (1, 1, 'ZELDA QUIMBY', 'x', 'x', NULL), (2, 2, 'Al', 'New Delhi', 'active', '1990-05-12');
INSERT INTO charges VALUES (1, 1, '{"payer": {"mail": "Zelda\\u0040corp.test", "contact": "+919876501234"}}'), (2, 2, '{"amount": 1}');
INSERT INTO messages VALUES (1, 1, '+91 98765 01234'), (2, 2, 'nobody');
INSERT INTO pictures VALUES (1, 1, '/avatars/0190a5b2-7c3d-7e4f-8a1b-2c3d4e5f6071/small.png'), (2, 2, '/avatars/none.png');`

func leftoverPolicy(t *testing.T, title, response, receiver, path string) string {
	t.Helper()
	return writeFile(t, "policy.json", []byte(fmt.Sprintf(`{"version": 1, "columns": {"id": "keep", "customer_id": "keep"}, "tables": {
		"customers": {"name": "person_name", "email": "email", "phone": "phone", "uuid": "uuid", "city": "redact", "status": "redact",
			"born_on": "date_shift"},
		"leads": {"full_title": %s, "city": "keep", "status": "keep", "seen_on": "keep"},
		"charges": {"response": %s}, "messages": {"receiver": %s}, "pictures": {"path": %s}}}`, title, response, receiver, path)))
}

func TestLeftoversBlock(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, leftoverSchema)
	mustExec(t, db, leftoverData)
	secrets := []string{"zelda", "quimby", "9876501234", "98765 01234", "0190a5b2"}
	const keep, accept = `"keep"`, `{"action": "keep", "allow_leftovers": true}`
	hits := []string{
		"leads.full_title (keep): 1 row(s) with an original of customers.name",
		"charges.response (keep): 1 row(s) with an original of customers.email, customers.phone",
		"messages.receiver (keep): 1 row(s) with an original of customers.phone",
		"pictures.path (keep): 1 row(s) with an original of customers.uuid",
	}
	masks := []string{`"person_name"`, `"redact"`, `"phone"`, `"redact"`}
	for i := range hits {
		cols := append([]string(nil), masks...)
		cols[i] = keep
		pol := leftoverPolicy(t, cols[0], cols[1], cols[2], cols[3])
		for _, dry := range []bool{false, true} {
			dir := t.TempDir()
			args := []string{"customers:1", "--policy", pol, "--out", filepath.Join(dir, "slice.sql")}
			if dry {
				args = []string{"customers:1", "--policy", pol, "--dry-run"}
			}
			out := command(t, src, stableKey, args...)
			if out.code != cli.ExitFailure || !strings.Contains(out.stderr, hits[i]) || !strings.Contains(out.stderr, "nothing was exported") {
				t.Errorf("exit %d, no %q in:\n%s", out.code, hits[i], out.stderr)
			}
			if dry != strings.Contains(out.stdout, hits[i]) {
				t.Errorf("dry run %v:\n%s", dry, out.stdout)
			}
			for j, other := range hits {
				if j != i && strings.Contains(out.stderr, other) {
					t.Errorf("reports a masked column: %s", other)
				}
			}
			low := strings.ToLower(out.stdout + out.stderr)
			for _, secret := range secrets {
				if strings.Contains(low, secret) {
					t.Errorf("shows %q", secret)
				}
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
				t.Errorf("left %v, %v", files, err)
			}
		}
	}

	// Accepting one column does not accept the others.
	out := command(t, src, stableKey, "customers:1", "--policy", leftoverPolicy(t, keep, accept, masks[2], masks[3]))
	if out.code != cli.ExitFailure || out.stdout != "" || !strings.Contains(out.stderr, "\n  "+hits[0]) || strings.Contains(out.stderr, "\n  "+hits[1]) {
		t.Errorf("exit %d\n%s", out.code, out.stderr)
	}
	pol := leftoverPolicy(t, masks[0], accept, masks[2], masks[3])
	out = maskedPull(t, src, stableKey, "customers:1", "--policy", pol)
	if !strings.Contains(out.stderr, "warning: "+hits[1]) || !strings.Contains(out.stderr, "accepted by allow_leftovers") {
		t.Errorf("an accepted match must be shown:\n%s", out.stderr)
	}
	if out = command(t, src, nil, "policy", "check", "--policy", pol); out.code != cli.ExitOK || strings.Count(out.stdout, "allow_leftovers:") != 1 ||
		!strings.Contains(out.stdout, "allow_leftovers: charges.response") {
		t.Errorf("exit %d\n%s", out.code, out.stdout)
	}

	// Everything masked passes, and so do common values in kept columns.
	maskedPull(t, src, stableKey, "customers:1", "--policy", leftoverPolicy(t, masks[0], masks[1], masks[2], masks[3]))
	out = maskedPull(t, src, stableKey, "customers:2", "--policy", leftoverPolicy(t, keep, keep, keep, keep))
	if !strings.Contains(out.stderr, "looked for 3 original value(s) of masked columns, 0 column(s) hold some. Not looked for: 3 too short or too common, 1 dates") {
		t.Errorf("got:\n%s", out.stderr)
	}
	if out := pull(t, src, "customers:1"); strings.Contains(out.stderr, "leftover") {
		t.Errorf("the check ran without a policy:\n%s", out.stderr)
	}
}

func TestEncryptedValuesWarn(t *testing.T) {
	needMySQL(t)
	src, db := newDatabase(t, "CREATE TABLE vault (id INT PRIMARY KEY, a TEXT, b TEXT, c TEXT, d TEXT NOT NULL, e TEXT)")
	iv := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	secret := base64.StdEncoding.EncodeToString([]byte(`{"iv":"` + iv + `","value":"bWFkZSB1cA==","mac":"00ff","tag":""}`))
	mustExec(t, db, "INSERT INTO vault VALUES (1, '"+secret+"', '"+secret+"', '"+secret+"', '"+secret+"', 'plain')")
	pol := writeFile(t, "p.json", []byte(`{"version": 1, "tables": {"vault": {"id": "keep", "a": "hash", "b": "keep", "c": "null", "d": "hash", "e": "keep"}}}`))
	for _, args := range [][]string{{"vault:1", "--policy", pol}, {"vault:1", "--policy", pol, "--dry-run"}} {
		out := maskedPull(t, src, nil, args...)
		for _, want := range []string{
			"vault.a holds values encrypted by Laravel, and hash makes the application fail when it decrypts them; use null",
			"vault.b holds values encrypted by Laravel, and a copy can be read only with the APP_KEY",
			"vault.d holds values encrypted by Laravel, and hash makes the application fail when it decrypts them; the column is NOT NULL",
		} {
			if !strings.Contains(out.stderr, want) {
				t.Errorf("no %q in:\n%s", want, out.stderr)
			}
		}
		if strings.Contains(out.stderr, "vault.c") || strings.Contains(out.stderr, "vault.e") || strings.Contains(out.stderr, secret[:20]) {
			t.Errorf("got:\n%s", out.stderr)
		}
	}
}
