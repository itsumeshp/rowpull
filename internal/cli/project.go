package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/relations"
)

// project is the rowpull.json of the current directory or a parent of it.
type project struct {
	*config.File
	path string
	name string // The path as seen from the current directory.
	disk []byte // What the file held when it was last read or written, nil if new.
	// database is a name that the next save adds to the file. Empty if there is none.
	database string
}

// findProject returns nil if there is no file.
func findProject(dir string) (*project, error) {
	path, ok, err := config.Find(dir)
	if err != nil {
		return nil, fmt.Errorf("look for %s: %w", config.Name, err)
	}
	if !ok {
		return nil, nil
	}
	return readProject(dir, path)
}

func readProject(dir, path string) (*project, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	f, err := config.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &project{File: f, path: path, name: shorten(dir, path), disk: data}, nil
}

// newProject is a file that does not exist yet. In a git repository it belongs
// to the root, where every folder below finds it.
func newProject(dir string) *project {
	root, ok := config.RepoRoot(dir)
	if !ok {
		root = dir
	}
	path := filepath.Join(root, config.Name)
	return &project{File: config.New(), path: path, name: shorten(dir, path)}
}

// save writes the file, unless somebody else has changed it in the meantime.
func (p *project) save() error {
	f := *p.File
	if p.database != "" {
		f.Databases = append(slices.Clone(f.Databases), p.database)
	}
	data, err := f.Format()
	if err != nil {
		return fmt.Errorf("format %s: %w", config.Name, err)
	}
	now, err := os.ReadFile(p.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", p.path, err)
	}
	if exists := err == nil; exists != (p.disk != nil) || !bytes.Equal(now, p.disk) {
		return fmt.Errorf("%s was changed by something else, so it was not overwritten. Run the command again", p.path)
	}
	if p.disk != nil && bytes.Equal(data, p.disk) {
		return nil
	}
	path, mode := p.path, os.FileMode(0o644) // It holds decisions and no data.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	err = replaceFile(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	if err != nil {
		return fmt.Errorf("write %s: %w", p.path, err)
	}
	p.File.Databases, p.database, p.disk = f.Databases, "", data
	return nil
}

// shorten shows a path relative to dir if that is shorter.
func shorten(dir, path string) string {
	if rel, err := filepath.Rel(dir, path); err == nil && len(rel) < len(path) {
		return rel
	}
	return path
}

// loadRelations returns the relations and the name of the file they are from.
// --relations replaces the relations of rowpull.json, the two are never mixed.
func (c settings) loadRelations() (relations.Config, string, error) {
	if c.relations != "" {
		data, err := os.ReadFile(c.relations)
		if err != nil {
			return relations.Config{}, "", fmt.Errorf("read relations file: %w", err)
		}
		rel, err := relations.Parse(data)
		if err != nil {
			return relations.Config{}, "", fmt.Errorf("relations file %s: %w", c.relations, err)
		}
		return rel, "relations file " + c.relations, nil
	}
	if c.project != nil {
		return c.project.Relations, "relations in " + c.project.path, nil
	}
	return relations.Config{}, "", nil
}
