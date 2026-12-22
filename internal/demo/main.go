// Command demo shows rowpull from the first run to the local copy, with the fake
// shop. It is started by 'make demo' and asks nothing. It fails if a step does
// not behave as expected.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	_ "github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/fixture"
	"github.com/itsumeshp/rowpull/internal/cli"
)

// The address and the passwords belong to docker-compose.yml. They are fixed, so
// the demo can never reach another MySQL.
const (
	address = "127.0.0.1:33306"
	root    = "root:rowpull_throwaway"
	reader  = "reader:reader_throwaway"
	seed    = "orders:48213"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nDEMO FAILED: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("\nEverything behaved as expected.")
}

type demo struct {
	ctx           context.Context
	db            *sql.DB
	dir           string
	source, local string
	step          int
}

func run(ctx context.Context) (err error) {
	db, err := sql.Open("mysql", root+"@tcp("+address+")/?multiStatements=true&timeout=3s")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1) // USE stays in effect.
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("no MySQL at %s, start it with 'make up': %w", address, err)
	}
	dir, err := os.MkdirTemp("", "rowpull-demo-")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("rowpull_test_demo_%d_", os.Getpid()) // The reader may read databases with this prefix.
	d := &demo{ctx: ctx, db: db, dir: dir, source: name + "shop", local: name + "local"}
	var created []string
	defer func() {
		d.heading("Clean up what the demo created")
		for _, database := range created {
			if _, dropErr := db.Exec("DROP DATABASE " + database); dropErr != nil {
				err = errors.Join(err, dropErr)
				continue
			}
			fmt.Println("  dropped database", database)
		}
		err = errors.Join(err, os.RemoveAll(dir))
		fmt.Println("  removed", dir)
	}()
	for _, database := range []struct{ name, sql string }{{d.source, fixture.Schema + "\n" + fixture.Data}, {d.local, fixture.Schema}} {
		if _, err := db.ExecContext(ctx, fixture.Reader+"\nCREATE DATABASE "+database.name); err != nil {
			return err
		}
		created = append(created, database.name)
		if _, err := db.ExecContext(ctx, "USE "+database.name+";\n"+database.sql); err != nil {
			return fmt.Errorf("fill %s: %w", database.name, err)
		}
	}
	return d.story()
}

func (d *demo) heading(text string) {
	d.step++
	fmt.Printf("\n%d. %s\n", d.step, text)
}

// rowpull runs the command and checks the exit code and the messages. answers is
// nil when there is no terminal.
func (d *demo) rowpull(answers []string, code int, want string, args ...string) error {
	fmt.Println("  $ rowpull " + strings.Join(args, " "))
	var stdout, stderr bytes.Buffer
	env := cli.Env{Stdout: &stdout, Stderr: &stderr, Dir: d.dir, StdoutTerminal: true, Getenv: func(name string) string {
		return map[string]string{
			"ROWPULL_DSN":       reader + "@tcp(" + address + ")/" + d.source,
			"ROWPULL_LOCAL_DSN": root + "@tcp(" + address + ")/" + d.local,
		}[name]
	}}
	if answers != nil {
		env.Interactive, env.Stdin = true, strings.NewReader(strings.Join(answers, "\n")+"\n")
	}
	got := cli.RunEnv(d.ctx, args, env)
	if answers == nil {
		for _, line := range strings.Split(strings.TrimSpace(stdout.String()+stderr.String()), "\n") {
			fmt.Println("    " + line)
		}
	}
	if got != code || !strings.Contains(stdout.String()+stderr.String(), want) {
		return fmt.Errorf("rowpull %s: exit code %d, want %d and the text %q. Output:\n%s%s",
			strings.Join(args, " "), got, code, want, stdout.String(), stderr.String())
	}
	return nil
}

func (d *demo) story() error {
	exported := filepath.Join(d.dir, "orders-48213.sql")

	d.heading("Without a setup nothing is exported")
	if err := d.rowpull(nil, cli.ExitUsage, "refusing to export", seed); err != nil {
		return err
	}
	if _, err := os.Stat(exported); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the refused export left a file")
	}

	d.heading("Set up once. The demo accepts the links, keeps times and types, and masks the rest")
	if err := d.setup(); err != nil {
		return err
	}

	d.heading("Export one order. This is the daily command")
	if err := d.rowpull(nil, cli.ExitOK, "wrote orders-48213.sql", seed); err != nil {
		return err
	}

	d.heading("Load it into a local database. Here it is on the server of the source, so that needs a flag")
	if err := d.rowpull(nil, cli.ExitFailure, "same MySQL server as the source", seed, "--load", "--yes"); err != nil {
		return err
	}
	if err := d.rowpull(nil, cli.ExitOK, "loaded ", seed, "--load", "--yes", "--allow-same-server"); err != nil {
		return err
	}

	d.heading("Original beside copy")
	if err := d.compare(); err != nil {
		return err
	}

	d.heading("Somebody adds a column. Nobody has decided about it, so the export stops")
	_, err := d.db.ExecContext(d.ctx, "ALTER TABLE "+d.source+".orders ADD COLUMN raw_request VARCHAR(200) NULL; "+
		"UPDATE "+d.source+".orders o JOIN "+d.source+".users u ON u.id = o.user_id SET o.raw_request = u.email WHERE o.id = 48213")
	if err != nil {
		return err
	}
	if err := d.rowpull(nil, cli.ExitFailure, "raw_request", seed); err != nil {
		return err
	}

	d.heading("Somebody keeps it by mistake. It holds the customer's email, so the export stops again")
	if err := d.rowpull([]string{"k", "n"}, cli.ExitOK, "saved rowpull.json", "init", seed); err != nil {
		return err
	}
	if err := os.Remove(exported); err != nil {
		return err
	}
	if err := d.rowpull(nil, cli.ExitFailure, "orders.raw_request (keep): 1 row(s) with an original of", seed); err != nil {
		return err
	}
	if _, err := os.Stat(exported); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the blocked export left a file")
	}
	return nil
}

// setup answers the questions of init: accept the links, keep times and types,
// and take the suggested mask for everything else.
func (d *demo) setup() error {
	if err := d.rowpull([]string{"", "keep", "keep", "", "", "", "n"}, cli.ExitOK, "saved rowpull.json", "init", seed); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(d.dir, "rowpull.json"))
	if err != nil {
		return err
	}
	for _, never := range []string{"throwaway", address, "review"} {
		if bytes.Contains(data, []byte(never)) {
			return fmt.Errorf("rowpull.json contains %q", never)
		}
	}
	fmt.Println("    7 answers gave rowpull.json, without a password and with a decision for every column")
	return nil
}

// compare shows the customer of the order in both databases.
func (d *demo) compare() error {
	read := func(database string) (out [5]string, err error) {
		err = d.db.QueryRowContext(d.ctx, "SELECT u.name, u.email, COALESCE(u.phone, ''), CAST(o.total AS CHAR), "+
			"CAST((SELECT COUNT(*) FROM "+database+".order_items i WHERE i.order_id = o.id) AS CHAR) FROM "+database+".orders o JOIN "+
			database+".users u ON u.id = o.user_id WHERE o.id = 48213").Scan(&out[0], &out[1], &out[2], &out[3], &out[4])
		return out, err
	}
	original, err := read(d.source)
	if err != nil {
		return fmt.Errorf("read the original: %w", err)
	}
	copied, err := read(d.local)
	if err != nil {
		return fmt.Errorf("read the copy: %w", err)
	}
	fmt.Printf("    %-12s %-32s %s\n", "", "original (fake shop)", "copy")
	for i, label := range []string{"name", "email", "phone", "order total", "order items"} {
		fmt.Printf("    %-12s %-32s %s\n", label, original[i], copied[i])
		if masked := i < 3; masked == (original[i] == copied[i]) {
			return fmt.Errorf("%s: masked must differ and kept must be equal", label)
		}
	}
	return nil
}
