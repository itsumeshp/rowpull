package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/itsumeshp/rowpull/internal/config"
	"github.com/itsumeshp/rowpull/internal/mask"
	"github.com/itsumeshp/rowpull/internal/policy"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

func parsePolicyArgs(args []string) (settings, error) {
	var cfg settings
	flags := flag.NewFlagSet("rowpull policy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.StringVar(&cfg.dsn, "dsn", "", "")
	flags.BoolVar(&cfg.allowOther, "allow-other-database", false, "")
	flags.StringVar(&cfg.policy, "policy", "", "")
	flags.StringVar(&cfg.relations, "relations", "", "")
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cfg.command, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if cfg.command != "init" && cfg.command != "check" || flags.NArg() > 0 {
		return cfg, errors.New("use 'rowpull policy init --policy FILE' or 'rowpull policy check --policy FILE'")
	}
	if cfg.policy == "" && cfg.command == "init" {
		return cfg, errors.New("--policy is required. To set up " + config.Name + ", use 'rowpull init'")
	}
	return cfg, nil
}

func readPolicy(path string) (*policy.Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	p, err := policy.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("policy %s: %w", path, err)
	}
	return p, nil
}

// loadPolicy returns the policy and the name of its file. --policy replaces the
// policy of rowpull.json, the two are never mixed.
func (c settings) loadPolicy(env Env) (*policy.Policy, string, error) {
	switch {
	case c.policy != "":
		p, err := readPolicy(c.policy)
		return p, c.policy, err
	case c.usesProject():
		return c.project.Policy, shorten(env.Dir, c.project.path), nil
	}
	return nil, "", nil
}

func runPolicy(ctx context.Context, cfg settings, env Env) error {
	stdout, stderr := io.Writer(cleaner{env.Stdout}), env.Stderr
	p, name, err := cfg.loadPolicy(env)
	created := cfg.command == "init" && errors.Is(err, fs.ErrNotExist)
	if created {
		p, err = policy.New(), nil
	}
	if err != nil {
		return err
	}
	snap, sc, _, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = snap.Close() }() // Read-only, nothing can be lost.
	// Columns that the user cannot read are invisible. A policy without them
	// would look complete.
	if err := snap.CheckReadable(ctx, sc); err != nil {
		return err
	}
	if cfg.command == "init" {
		if err := initPolicy(cfg.policy, p, sc, created, stdout); err != nil {
			return err
		}
	}
	problems, err := policy.Check(ctx, snap, sc, p)
	if err != nil {
		return fmt.Errorf("check policy: %w", err)
	}
	if cfg.command == "check" {
		for _, c := range p.Coverage(sc) {
			if _, err := fmt.Fprintln(stdout, c); err != nil {
				return err
			}
		}
	}
	if cfg.command == "check" {
		for _, column := range p.Leftovers() {
			if _, err := fmt.Fprintf(stdout, "allow_leftovers: %s may hold originals of masked columns\n", column); err != nil {
				return err
			}
		}
	}
	if cfg.command == "check" {
		for _, ref := range p.MovedBirths(sc) { // A warning and no problem, so the result stays the same.
			if _, err := fmt.Fprintf(stdout, "warning: %s is a date of birth and only moved, use null or a fixed date\n", ref); err != nil {
				return err
			}
		}
		for _, ref := range p.ShownPersonal(sc) {
			if _, err := fmt.Fprintf(stdout, "warning: %s looks personal, but is copied as it is. %s\n", ref, markAdvice); err != nil {
				return err
			}
		}
	}
	for _, problem := range problems {
		if _, err := fmt.Fprintln(stdout, problem); err != nil {
			return err
		}
	}
	switch {
	case cfg.command == "init":
		logf(stderr, "%d problem(s) left, check every suggestion before you trust the policy", len(problems))
		return nil
	case len(problems) > 0:
		return fmt.Errorf("policy %s has %d problem(s)", name, len(problems))
	}
	logf(stderr, "policy %s has a valid decision for every column of %d table(s)", name, len(sc.Tables))
	return nil
}

func initPolicy(path string, p *policy.Policy, sc *schema.Schema, created bool, stdout io.Writer) error {
	added := policy.Merge(sc, p)
	for _, a := range added {
		if _, err := fmt.Fprintf(stdout, "added: %s\n", a); err != nil {
			return err
		}
	}
	if len(added) == 0 && !created {
		return nil // Leave the file alone, with the formatting of its author.
	}
	data, err := p.Format()
	if err != nil {
		return err
	}
	// What is written must be readable again and mean the same.
	if again, err := policy.Parse(data); err != nil {
		return fmt.Errorf("format policy: %w", err)
	} else if text, err := again.Format(); err != nil || !bytes.Equal(text, data) {
		return errors.New("format policy: the result does not read back the same")
	}
	mode := os.FileMode(0o644) // It holds decisions and no data.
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
		return fmt.Errorf("write policy: %w", err)
	}
	return nil
}

// printMasks lists for each table of the slice what happens to its columns. It
// prints names and actions only, also for fixed values.
func printMasks(w io.Writer, res *slice.Result, sc *schema.Schema, pol *policy.Policy, open []policy.Problem) error {
	if pol == nil {
		_, err := fmt.Fprintln(w, "\nMASKING: none. Without --policy an export is refused, unless --unsafe-no-mask is given.")
		return err
	}
	decisions := pol.Decisions(sc)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "\nTABLE\tKEPT\tMASKED")
	for _, tr := range res.Tables {
		kept := 0
		var masked []string
		for i, c := range tr.Table.Columns {
			d, ok := decisions[schema.ColumnRef{Table: tr.Table, Col: i}]
			switch {
			case ok && d.Action == mask.Keep:
				kept++
			case ok && d.Masks():
				masked = append(masked, c.Name+"="+string(d.Action))
			}
		}
		if len(masked) == 0 {
			masked = []string{"-"}
		}
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%s\n", tr.Table.Name, kept, strings.Join(masked, ", "))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(open) == 0 {
		_, err := fmt.Fprintln(w, "\nBLOCKING: nothing")
		return err
	}
	_, _ = fmt.Fprintln(w, "\nBLOCKING:")
	for _, p := range open {
		if _, err := fmt.Fprintln(w, "  "+p.String()); err != nil {
			return err
		}
	}
	return nil
}
