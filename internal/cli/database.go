package cli

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/source"
	"github.com/itsumeshp/rowpull/internal/ui"
)

// checkDatabase makes sure that rowpull.json belongs to the connected database. The
// variable with the address belongs to the terminal and the file to the folder, so
// after a change of folder they may not fit. It runs before any row is read, and it
// asks only after its own connection is closed.
func (c *settings) checkDatabase(ctx context.Context, env Env) error {
	setup := c.command == "setup"
	if c.project == nil && (setup || c.command == "" && c.policy == "" && !c.unsafe && !c.dryRun) {
		c.project = newProject(env.Dir) // An export gets here only with a terminal, see complete.
	}
	decisions := c.usesProject() && c.command != "suggest"
	if c.project == nil || !decisions && c.relations != "" {
		return nil // Nothing of the file is used.
	}
	saves := setup || c.command == "" && env.UI != nil
	if len(c.project.Databases) == 0 && !saves {
		return nil // A file from before the check, and nothing will be written.
	}
	if setup || c.command == "" {
		c.showHeader(env)
	}
	done := newView(env, c.verbose).busy("Connecting")
	name, foldCase, err := currentDatabase(ctx, c.dsn)
	done()
	if err != nil {
		return err
	}
	// A name that the file cannot hold is never saved, or the file would be unusable.
	storable := config.CheckDatabase(name) == nil
	switch {
	case c.project.disk == nil:
		if env.UI != nil {
			if err := c.askNew(ctx, env, name); err != nil {
				return err
			}
		}
	case len(c.project.Databases) > 0:
		if listed(c.project.Databases, name, foldCase) {
			return nil
		}
		return c.otherDatabase(ctx, env, name, storable)
	case c.allowOther:
		return nil // Used once, so the file does not get the name.
	}
	if storable {
		c.project.database = name
	}
	return nil
}

func currentDatabase(ctx context.Context, dsn string) (name string, foldCase bool, err error) {
	snap, err := source.Open(ctx, dsn)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	if name, foldCase, err = snap.Database(ctx); err != nil {
		return "", false, fmt.Errorf("read the name of the database: %w", err)
	}
	return name, foldCase, nil
}

// listed compares names like the server does.
func listed(names []string, name string, foldCase bool) bool {
	for _, n := range names {
		if n == name || foldCase && strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// showHeader prints the header, once for each command.
func (c *settings) showHeader(env Env) {
	if env.UI != nil && !c.headed {
		c.headed = true
		env.UI.Print(header(*c)...)
	}
}

// askNew asks before a new file ties this folder to the database.
func (c *settings) askNew(ctx context.Context, env Env, name string) error {
	about := "Nothing is written. For another database, change --dsn."
	if c.sourceEnv != "" {
		about = "Nothing is written. For another database, set " + c.sourceEnv + " again."
	}
	page := func() []ui.Line {
		columns, _ := env.UI.Size()
		return []ui.Line{nil, ui.L("  This project has no " + config.Name + " yet. Your answers will be saved there."), nil,
			field("database", name), field("new file", ui.CutStart(c.project.path, columns-19)), nil}
	}
	at, err := env.UI.Ask(ctx, ui.Menu{Question: "Use database " + quoted(name) + " for this project?", Full: true, Page: page, Options: []ui.Option{
		{Label: "Yes", About: "The name of the database is saved with your answers."},
		{Label: "Cancel", About: about},
	}})
	if err == nil && at == 1 {
		err = ui.ErrCancelled
	}
	return err
}

// otherDatabase handles a database that the file is not for.
func (c *settings) otherDatabase(ctx context.Context, env Env, name string, storable bool) error {
	known := make([]string, len(c.project.Databases))
	for i, n := range c.project.Databases {
		known[i] = quoted(n)
	}
	list := strings.Join(known, ", ")
	from, fix := "--dsn", "Correct --dsn"
	if c.sourceEnv != "" {
		from, fix = c.sourceEnv, "Set "+c.sourceEnv+" for this project"
	}
	switch {
	case c.allowOther && env.UI == nil:
		logf(env.Stderr, "note: %s is for database %s, and %s is used this once", c.project.name, list, quoted(name))
		return nil
	case c.allowOther:
		env.UI.Print(ui.S(ui.Dim, "  "+c.project.name+" is for "+list+". Another database is used this once."))
		return nil
	case env.UI == nil:
		return fmt.Errorf("%s is for database %s, but %s leads to %s, so nothing was read. %s, or add --allow-other-database",
			c.project.name, list, from, quoted(name), fix)
	}
	c.showHeader(env)
	page := func() []ui.Line { return c.otherPage(env, name) }
	env.UI.PrintWhole(page()...) // The command must stay complete.
	options := []ui.Option{
		{Label: "Cancel", About: "Nothing is read or written."},
		{Label: "Use it this once", About: "The name is not saved. New decisions about columns still go into " + config.Name + "."},
	}
	if storable {
		options = append(options, ui.Option{Label: "Always allow it for this project", About: "Adds " + quoted(name) + " to " + config.Name + " now."})
	}
	at, err := env.UI.Ask(ctx, ui.Menu{Question: "What do you want to do?", Options: options,
		Page: func() []ui.Line { return append(header(*c), page()...) }})
	switch {
	case err != nil:
		return err
	case at == 0:
		return ui.ErrCancelled
	case at == 2:
		c.project.database = name
		return c.saveProject(env)
	}
	return nil
}

// otherPage says what does not fit, and how to switch.
func (c *settings) otherPage(env Env, name string) []ui.Line {
	columns, _ := env.UI.Size()
	out := []ui.Line{nil, {{Style: ui.Warn, Text: "  ! OTHER DATABASE   "}, {Text: "The decisions here were made for another one."}}, nil,
		field("connected to", name)}
	label := "decided for"
	for _, part := range ui.Wrap(strings.Join(c.project.Databases, ", "), columns-19) {
		out = append(out, field(label, part))
		label = ""
	}
	out = append(out, field("in the file", ui.CutStart(c.project.path, columns-19)), nil)
	text := func(s string) {
		for _, part := range ui.Wrap(s, columns-4) {
			out = append(out, ui.L("  "+part))
		}
	}
	if c.sourceEnv == "" {
		text("If this is a mistake, cancel. Then correct --dsn, or go to the right folder.")
		return append(out, nil)
	}
	text("If this is a mistake, cancel. Then go to the right folder, or switch:")
	out = append(out, ui.S(ui.Accent, "    "+setVariable(c.sourceEnv, "user:password@tcp(host:3306)/"+url.PathEscape(c.project.Databases[0]))))
	if c.sourceEnv == config.DefaultSourceEnv {
		text(`To avoid this for good, give each project its own variable. Add for example "source_env": "SHOP_DSN" to ` + config.Name + ".")
	}
	return append(out, nil)
}

// saveProject saves rowpull.json, and says so if an existing file gets the name of
// the database.
func (c settings) saveProject(env Env) error {
	name, old := c.project.database, c.project.disk != nil
	if err := c.project.save(); err != nil || name == "" || !old {
		return err
	}
	if env.UI == nil {
		logf(env.Stderr, "added database %s to %s", quoted(name), c.project.name)
		return nil
	}
	env.UI.Print(ui.Line{{Style: ui.Good, Text: "  ✓ "}, {Text: "Database " + quoted(name) + " saved in " + c.project.name}})
	return nil
}

// field is a line with a name and a value.
func field(name, value string) ui.Line {
	return ui.Line{{Text: "    " + ui.Pad(name, 14)}, {Style: ui.Accent, Text: value}}
}

// quoted shows a name from the database or the file on one line.
func quoted(name string) string { return `"` + ui.Clean(name) + `"` }
