package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const full = `{
  "version": 1,
  "databases": ["shop", "shop_staging"],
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
	if !slices.Equal(f.Databases, []string{"shop", "shop_staging"}) || f.SourceEnv != "SHOP_DSN" || f.LocalEnv != "LOCAL_DSN" || len(f.Relations.Polymorphic) != 1 || len(f.Policy.Tables["users"]) != 2 {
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

func TestDatabaseNames(t *testing.T) {
	odd := []string{"shop", `a "quoted" one`, `back\slash`, "दुकान", "<b>&", "with space", "tab\there", "x\u2028y", "it's", "a-b.c$", "me@home", strings.Repeat("é", 64)}
	f := New()
	f.Databases = odd
	data, err := f.Format()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Parse(data); err != nil || !slices.Equal(again.Databases, odd) {
		t.Errorf("read %v, %v from\n%s", again, err, data)
	}
	if !bytes.HasPrefix(data, []byte("{\n  \"version\": 1,\n  \"databases\": [\"shop\", ")) || !bytes.Contains(data, []byte("<b>&")) {
		t.Errorf("unexpected form:\n%s", data)
	}
	for _, bad := range []string{"", "root:hunter2@tcp(db:3306)/shop", "root:hunter2@/shop", "tcp(hunter2:3306)/shop", "mysql://root:hunter2@db/shop", "root:hunter2@db",
		"reader@hunter2/shop", "hunter2:3306/shop", "mysql:host=hunter2;dbname=shop", "Server=hunter2;Uid=root", strings.Repeat("hunter2", 10), "hunter2\xff"} {
		if err := CheckDatabase(bad); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q gives %v", bad, err)
		}
		f.Databases = []string{bad}
		if data, err := f.Format(); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q was written, or is in the error: %v\n%s", bad, err, data)
		}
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
		{"DSN in the databases", `{"version": 1, "tables": {}, "databases": ["shop", "u:hunter2@tcp(h)/d"]}`, "never a connection string"},
		{"DSN instead of the databases", `{"version": 1, "tables": {}, "databases": "u:hunter2@tcp(h)/d"}`, "list of database names"},
		{"databases of another type", `{"version": 1, "tables": {}, "databases": ["hunter2", 5]}`, "list of database names"},
		{"no database in the list", `{"version": 1, "tables": {}, "databases": []}`, "list of database names"},
		{"null as databases", `{"version": 1, "tables": {}, "databases": null}`, "list of database names"},
		{"null as a database", `{"version": 1, "tables": {}, "databases": [null]}`, "empty name"},
		{"empty database", `{"version": 1, "tables": {}, "databases": ["hunter2", ""]}`, "empty name"},
		{"database twice", `{"version": 1, "tables": {}, "databases": ["hunter2", "hunter2"]}`, "same name twice"},
		{"databases twice", `{"version": 1, "tables": {}, "databases": ["a"], "databases": ["b"]}`, `duplicate key "databases"`},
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
