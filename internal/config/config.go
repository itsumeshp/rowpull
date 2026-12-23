// Package config reads and writes rowpull.json, which holds the masking policy
// and the relations of a project. It is made to be committed, so it holds names
// of environment variables and never a connection string.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/relations"
)

// Name is the file name that rowpull looks for.
const Name = "rowpull.json"

// Default names of the environment variables with the connection strings.
const (
	DefaultSourceEnv = "ROWPULL_DSN"
	DefaultLocalEnv  = "ROWPULL_LOCAL_DSN"
)

// File is the content of rowpull.json: a policy file with four more fields.
type File struct {
	Policy    *policy.Policy
	Relations relations.Config
	Databases []string // Names of the source databases that the decisions are for. Empty if unknown.
	SourceEnv string   // Empty for the default.
	LocalEnv  string   // Empty for the default.
}

// New returns an empty file.
func New() *File { return &File{Policy: policy.New()} }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Parse reads the file. Unknown and repeated keys are errors on every level.
func Parse(data []byte) (*File, error) {
	fields, err := split(data)
	if err != nil {
		return nil, err
	}
	f := New()
	var rest []string // The fields of a plain policy file.
	for _, field := range fields {
		switch field.name {
		case "version", "columns", "tables":
			rest = append(rest, `"`+field.name+`": `+string(field.value))
		case "relations":
			if f.Relations, err = relations.Parse(field.value); err != nil {
				return nil, fmt.Errorf("relations: %w", err)
			}
		case "databases":
			if f.Databases, err = parseDatabases(field.value); err != nil {
				return nil, err
			}
		case "source_env", "local_env":
			var name string
			if json.Unmarshal(field.value, &name) != nil || !envName.MatchString(name) {
				// The value may be a connection string, so it is not repeated.
				return nil, fmt.Errorf("%s must be the name of an environment variable, never a connection string", field.name)
			}
			if field.name == "source_env" {
				f.SourceEnv = name
			} else {
				f.LocalEnv = name
			}
		default:
			return nil, fmt.Errorf("unknown field %q", field.name)
		}
	}
	if f.Policy, err = policy.Parse([]byte("{" + strings.Join(rest, ", ") + "}")); err != nil {
		return nil, err
	}
	return f, nil
}

// connection matches the usual forms of a connection string.
var connection = regexp.MustCompile(`(?is)://|:.*@|:\d+/|@.*/|\(.*\)/|\b(host|server|user|uid|password|pwd|dbname)\s*=`)

// CheckDatabase reports why a name cannot be stored. The error does not repeat it,
// because it may be a connection string.
func CheckDatabase(name string) error {
	const longest = 64 // The limit of MySQL.
	switch {
	case name == "":
		return errors.New("databases has an empty name")
	case connection.MatchString(name):
		return errors.New("databases must hold only names of databases, never a connection string")
	case !utf8.ValidString(name) || utf8.RuneCountInString(name) > longest:
		return errors.New("databases has a name that MySQL does not allow")
	}
	return nil
}

func parseDatabases(value []byte) ([]string, error) {
	var names []string
	if json.Unmarshal(value, &names) != nil || len(names) == 0 {
		return nil, errors.New(`databases must be a list of database names, such as ["shop"]. Leave it out if you do not know them`)
	}
	for i, name := range names {
		if err := CheckDatabase(name); err != nil {
			return nil, err
		}
		if slices.Contains(names[:i], name) {
			return nil, errors.New("databases has the same name twice")
		}
	}
	return names, nil
}

type field struct {
	name  string
	value json.RawMessage
}

// split returns the members of the outer object.
func split(data []byte) ([]field, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	invalid := func() error { return fmt.Errorf("invalid JSON near byte %d", dec.InputOffset()) }
	if tok, err := dec.Token(); err != nil {
		return nil, invalid()
	} else if tok != json.Delim('{') {
		return nil, errors.New("the file must be a JSON object")
	}
	var out []field
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, invalid()
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate key %q", name)
		}
		seen[name] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, invalid()
		}
		out = append(out, field{name, value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, invalid()
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is extra content after the object")
	}
	return out, nil
}

// Format writes the file in a fixed order, so that changes give small diffs.
func (f *File) Format() ([]byte, error) {
	text, err := f.Policy.Format()
	if err != nil {
		return nil, err
	}
	var extra strings.Builder
	if len(f.Databases) > 0 {
		names := make([]string, len(f.Databases))
		for i, name := range f.Databases {
			if names[i], err = quote(name); err != nil {
				return nil, err
			}
		}
		extra.WriteString(`  "databases": [` + strings.Join(names, ", ") + "],\n")
	}
	for _, env := range []struct{ field, name string }{{"source_env", f.SourceEnv}, {"local_env", f.LocalEnv}} {
		if env.name != "" {
			fmt.Fprintf(&extra, "  %q: %q,\n", env.field, env.name)
		}
	}
	r := f.Relations
	if len(r.ForeignKeys)+len(r.Polymorphic)+len(r.Ignore) > 0 {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("  ", "  ")
		if err := enc.Encode(r); err != nil {
			return nil, err
		}
		extra.WriteString(`  "relations": ` + strings.TrimSpace(b.String()) + ",\n")
	}
	first := fmt.Sprintf("{\n  \"version\": %d,\n", policy.Version)
	rest, ok := bytes.CutPrefix(text, []byte(first))
	if !ok {
		return nil, errors.New("unexpected policy format")
	}
	out := []byte(first + extra.String() + string(rest))
	// What is written must be readable again and mean the same.
	again, err := Parse(out)
	if err != nil {
		return nil, fmt.Errorf("the result does not read back: %w", err)
	}
	if text2, err := again.Policy.Format(); err != nil || !bytes.Equal(text, text2) {
		return nil, errors.New("the result does not read back the same")
	}
	if !slices.Equal(f.Databases, again.Databases) {
		return nil, errors.New("the databases do not read back the same")
	}
	return out, nil
}

func quote(text string) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(text)
	return strings.TrimSpace(b.String()), err
}

// Find looks for the file in dir and its parents, up to the root of the git
// repository. Outside a repository only dir itself counts, so that a file
// that somebody else left in a shared parent is never used.
func Find(dir string) (string, bool, error) {
	places := []string{dir}
	if root, ok := RepoRoot(dir); ok {
		for places[len(places)-1] != root {
			places = append(places, filepath.Dir(places[len(places)-1]))
		}
	}
	for _, place := range places {
		path := filepath.Join(place, Name)
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return "", false, err
		case !info.Mode().IsRegular():
			return "", false, fmt.Errorf("%s is not a file", path)
		}
		return path, true, nil
	}
	return "", false, nil
}

// RepoRoot returns the root of the git repository around dir.
func RepoRoot(dir string) (string, bool) {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil { // A folder, or a file in a worktree.
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}
