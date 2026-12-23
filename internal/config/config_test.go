package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const full = `{
  "version": 1,
  "source_env": "SHOP_DSN",
  "local_env": "LOCAL_DSN",
  "relations": {
    "polymorphic": [{"table": "comments", "type_column": "t", "id_column": "i", "types": {"App\\Models\\Order": "orders"}}],
    "ignore": [{"table": "users", "columns": ["legacy_id"]}]
  },
  "columns": {"created_at": "keep"},
  "tables": {"users": {"id": "keep", "email": "email"}}
}`

func TestRoundTrip(t *testing.T) {
	f, err := Parse([]byte(full))
	if err != nil {
		t.Fatal(err)
	}
	if f.SourceEnv != "SHOP_DSN" || f.LocalEnv != "LOCAL_DSN" || len(f.Relations.Polymorphic) != 1 || len(f.Policy.Tables["users"]) != 2 {
		t.Errorf("read %+v", f)
	}
	first, err := f.Format()
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := again.Format()
	if err != nil || !bytes.Equal(first, second) {
		t.Errorf("not stable: %v\n%s\n%s", err, first, second)
	}
	if !bytes.Contains(first, []byte(`App\\Models\\Order`)) {
		t.Errorf("a type is lost:\n%s", first)
	}
	if empty, err := New().Format(); err != nil {
		t.Error(err)
	} else if _, err := Parse(empty); err != nil {
		t.Errorf("an empty file does not read back: %v", err)
	}
}

func TestParseIsStrict(t *testing.T) {
	const secret = "hunter2"
	tests := []struct{ name, text, want string }{
		{"unknown key", `{"version": 1, "tables": {}, "dsn": "u:hunter2@tcp(h)/d"}`, `unknown field "dsn"`},
		{"duplicate key", `{"version": 1, "tables": {}, "tables": {}}`, `duplicate key "tables"`},
		{"duplicate column", `{"version": 1, "tables": {"a": {"b": "keep", "b": "hash"}}}`, `duplicate key "tables.a.b"`},
		{"duplicate relation key", `{"version": 1, "tables": {}, "relations": {"ignore": [], "ignore": []}}`, `duplicate key "ignore"`},
		{"unknown relation key", `{"version": 1, "tables": {}, "relations": {"foreign": []}}`, "relations"},
		{"DSN instead of a name", `{"version": 1, "tables": {}, "source_env": "u:hunter2@tcp(h)/d"}`, "name of an environment variable"},
		{"local DSN instead of a name", `{"version": 1, "tables": {}, "local_env": "u:hunter2@tcp(h)/d"}`, "name of an environment variable"},
		{"name is no text", `{"version": 1, "tables": {}, "local_env": 5}`, "name of an environment variable"},
		{"no version", `{"tables": {}}`, "version"},
		{"extra content", `{"version": 1, "tables": {}} {}`, "extra content"},
		{"list", `[]`, "JSON object"},
		{"cut off", `{"version": 1`, "invalid JSON"},
		{"empty", ``, "invalid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.text))
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), secret) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestFind(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "repo")
	deep := filepath.Join(root, "app", "Models")
	for _, dir := range []string{deep, filepath.Join(root, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir string) string {
		path := filepath.Join(dir, Name)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	expect := func(dir, want string) {
		t.Helper()
		got, ok, err := Find(dir)
		if err != nil || got != want || ok != (want != "") {
			t.Errorf("Find(%s) = %q, %v, %v, want %q", dir, got, ok, err, want)
		}
	}
	above := write(outside)
	expect(deep, "") // The search stops at the root of the repository.
	expect(outside, above)
	expect(filepath.Dir(outside), "")
	atRoot := write(root)
	expect(deep, atRoot)
	near := write(deep)
	expect(deep, near)
	loose := filepath.Join(outside, "loose")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	expect(loose, "") // Without a repository only the directory itself counts.
	if err := os.Mkdir(filepath.Join(loose, Name), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Find(loose); err == nil {
		t.Error("a directory with the name must be an error")
	}
}
