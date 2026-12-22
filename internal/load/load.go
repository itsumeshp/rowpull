// Package load writes a slice into a local database. It is the only part of
// rowpull that changes a database, so it refuses whatever is not clearly a
// database on this machine.
package load

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/internal/dump"
	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
	"github.com/itsumeshp/rowpull/internal/source"
)

// Existing says what to do with rows whose key is already there.
type Existing string

// The choices. The empty value refuses the load.
const (
	Refuse  Existing = ""
	Skip    Existing = "skip"    // Leave the local row as it is.
	Replace Existing = "replace" // Overwrite the columns of the local row.
)

const batchSize = 100

// Target is a connection to the local database.
type Target struct {
	db       *sql.DB
	conn     *sql.Conn
	address  string
	password string
	id       source.Identity
	schema   *schema.Schema

	Database string
	Host     string // The name that the server gives itself.
	Version  string
}

// resolver is replaced in tests.
var resolver = net.DefaultResolver.LookupIPAddr

// localAddress returns the address to connect to, or an error if it is not
// certain that it is on this machine. A name is resolved here and never again,
// so it cannot change between the check and the connection.
func localAddress(ctx context.Context, network, addr string) (string, error) {
	switch network {
	case "unix":
		if !filepath.IsAbs(addr) {
			return "", errors.New("the socket needs an absolute path")
		}
		return addr, nil
	case "tcp":
	default:
		return "", fmt.Errorf("the network %q is not supported, use tcp or unix", network)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", errors.New("the address must be host:port")
	}
	var ips []net.IPAddr
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IPAddr{{IP: ip}}
	} else if ips, err = resolver(ctx, host); err != nil || len(ips) == 0 {
		return "", fmt.Errorf("cannot resolve %s", host)
	}
	for _, ip := range ips {
		if !ip.IP.IsLoopback() {
			return "", fmt.Errorf("%s is not this machine. Only 127.0.0.1, ::1, localhost and a local socket are allowed", host)
		}
	}
	// localhost is often ::1 and 127.0.0.1. Prefer the one MySQL listens on by default.
	slices.SortStableFunc(ips, func(a, b net.IPAddr) int { return len(a.IP.To4()) - len(b.IP.To4()) })
	return net.JoinHostPort(ips[len(ips)-1].IP.String(), port), nil
}

// Open checks the address and connects. Errors never contain the password.
func Open(ctx context.Context, dsn string) (*Target, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, errors.New("invalid local DSN, expected user:password@tcp(127.0.0.1:3306)/database")
	}
	if cfg.DBName == "" {
		return nil, errors.New("the local DSN has no database name")
	}
	if cfg.Addr, err = localAddress(ctx, cfg.Net, cfg.Addr); err != nil {
		return nil, fmt.Errorf("refusing to load: %w", err)
	}
	cfg.ParseTime, cfg.InterpolateParams, cfg.MultiStatements, cfg.AllowAllFiles = false, false, false, false
	cfg.Collation, cfg.Params = "", nil
	if err := cfg.Apply(mysql.Charset("utf8mb4", "")); err != nil {
		return nil, errors.New("cannot set the connection charset")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("invalid local DSN options")
	}
	t := &Target{db: sql.OpenDB(connector), Database: cfg.DBName, address: cfg.Addr, password: cfg.Passwd}
	if err := t.start(ctx); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("local database at %s: %w", cfg.Addr, t.clean(err))
	}
	return t, nil
}

func (t *Target) start(ctx context.Context) error {
	var err error
	if t.conn, err = t.db.Conn(ctx); err != nil {
		return err
	}
	for _, stmt := range []string{
		"SET SESSION foreign_key_checks = 0, time_zone = '+00:00', " +
			"sql_mode = 'STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO,ALLOW_INVALID_DATES'",
	} {
		if _, err := t.conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if t.id, err = source.ReadIdentity(ctx, t.conn); err != nil {
		return fmt.Errorf("cannot tell which server this is: %w", err)
	}
	if err := t.conn.QueryRowContext(ctx, "SELECT @@hostname, VERSION()").Scan(&t.Host, &t.Version); err != nil {
		return err
	}
	t.schema, err = schema.Load(ctx, t.conn, t.Database)
	return err
}

// Close ends the connection. Whatever is not committed is rolled back.
func (t *Target) Close() error {
	var err error
	if t.conn != nil {
		err = t.conn.Close()
	}
	return errors.Join(err, t.db.Close())
}

// Address returns where the target was found.
func (t *Target) Address() string { return t.address }

// IsLocal reports whether an address of a source is on this machine. For a tunnel
// it says yes as well.
func IsLocal(ctx context.Context, network, addr string) bool {
	_, err := localAddress(ctx, network, addr)
	return err == nil
}

// CheckNotSource fails if the target is the server of the source. A tunnel can make
// a remote server look local, so the servers are asked who they are. sourceLocal
// says whether the address of the source is on this machine. Only then can
// allowSame accept another database on the same server.
//
// related is set when two servers share a replication history: one may be a
// replica of the other, or the local one may come from a dump.
func (t *Target) CheckNotSource(src source.Identity, sourceLocal, allowSame bool) (related bool, err error) {
	switch {
	case t.id.Server == "" || src.Server == "":
		return false, errors.New("refusing to load: cannot tell whether the local server is the source")
	case !strings.EqualFold(t.id.Server, src.Server):
		return sharesHistory(t.id, src), nil
	case strings.EqualFold(t.id.Database, src.Database):
		return false, fmt.Errorf("refusing to load: %s at %s is the source database itself, perhaps through a tunnel", t.Database, t.address)
	case !sourceLocal:
		return false, fmt.Errorf("refusing to load: %s is the same MySQL server as the source, and the source is not on this machine, "+
			"so a tunnel or proxy leads to the remote server. Use the address of your own MySQL", t.address)
	case !allowSame:
		return false, fmt.Errorf("refusing to load: %s is the same MySQL server as the source. Through a tunnel or proxy this would write to the "+
			"remote server. Use the address of your own MySQL, or add --allow-same-server if the source really is a MySQL on this machine", t.address)
	}
	return false, nil
}

var serverUUID = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func sharesHistory(a, b source.Identity) bool {
	names := func(id source.Identity) []string {
		return append(serverUUID.FindAllString(strings.ToLower(id.History), -1), strings.ToLower(id.Server))
	}
	other := names(b)
	return slices.ContainsFunc(names(a), func(u string) bool { return slices.Contains(other, u) })
}

// Plan is what a load would do.
type Plan struct {
	Existing int      // Rows whose key is there already.
	Tables   []string // Tables with existing rows, with their number.
	existing map[*schema.Table][]bool
	local    map[*schema.Table]*schema.Table
}

// Counts says what happens to the rows of a slice.
type Counts struct{ New, Replaced, Kept int }

func (c Counts) String() string {
	return fmt.Sprintf("%d new, %d replaced, %d kept", c.New, c.Replaced, c.Kept)
}

func (c *Counts) add(o Counts) {
	c.New, c.Replaced, c.Kept = c.New+o.New, c.Replaced+o.Replaced, c.Kept+o.Kept
}

// Counts returns what Load will do.
func (p *Plan) Counts(existing Existing) (total Counts) {
	for t := range p.existing {
		total.add(p.countTable(t, existing))
	}
	return total
}

func (p *Plan) countTable(t *schema.Table, existing Existing) (c Counts) {
	for _, there := range p.existing[t] {
		switch {
		case !there:
			c.New++
		case existing == Replace && replaceable(t):
			c.Replaced++
		default:
			c.Kept++
		}
	}
	return c
}

// replaceable reports whether an existing row can differ from the one in the
// slice. Without a key, or with nothing but a key, it was found by its content.
func replaceable(t *schema.Table) bool { return len(t.Key) > 0 && len(updated(t)) > 0 }

func updated(t *schema.Table) (cols []int) {
	for i, c := range t.Columns {
		if !c.Generated && !slices.Contains(t.Key, i) {
			cols = append(cols, i)
		}
	}
	return cols
}

// Triggers lists the tables whose triggers will run. MySQL shows triggers only to
// users with the TRIGGER privilege, so the list can be incomplete.
func (p *Plan) Triggers(existing Existing) []string {
	var out []string
	for t, local := range p.local {
		c := p.countTable(t, existing)
		if c.New > 0 && local.HasInsertTrigger || c.Replaced > 0 && local.HasUpdateTrigger {
			out = append(out, local.Name)
		}
	}
	slices.Sort(out)
	return out
}

// Prepare compares the slice with the target. It changes nothing.
func (t *Target) Prepare(ctx context.Context, res *slice.Result) (*Plan, error) {
	plan := &Plan{existing: map[*schema.Table][]bool{}, local: map[*schema.Table]*schema.Table{}}
	var missing []string
	for _, tr := range res.Tables {
		local, ok := t.schema.Tables[tr.Table.Name]
		if !ok {
			missing = append(missing, tr.Table.Name)
			continue
		}
		if !strings.EqualFold(local.Engine, "InnoDB") {
			return nil, fmt.Errorf("the local table %s uses %s, so a failed load could not be undone", local.Name, local.Engine)
		}
		for _, c := range tr.Table.Columns {
			i, ok := local.ColumnIndex(c.Name)
			switch {
			case c.Generated:
			case !ok:
				missing = append(missing, tr.Table.Name+"."+c.Name)
			case local.Columns[i].Generated:
				return nil, fmt.Errorf("%s.%s is a generated column in the local database only, run your migrations", local.Name, c.Name)
			}
		}
		plan.local[tr.Table] = local
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the local database has no %s. Run your migrations first", strings.Join(missing, ", "))
	}
	for _, tr := range res.Tables {
		found, err := t.find(ctx, tr)
		if err != nil {
			return nil, fmt.Errorf("look for existing rows in %s: %w", tr.Table.Name, t.clean(err))
		}
		plan.existing[tr.Table] = found
		n := 0
		for _, f := range found {
			if f {
				n++
			}
		}
		if n > 0 {
			plan.Existing += n
			plan.Tables = append(plan.Tables, fmt.Sprintf("%s (%d)", tr.Table.Name, n))
		}
	}
	return plan, nil
}

// find reports for each row whether one with its key is already there.
func (t *Target) find(ctx context.Context, tr slice.TableRows) (found []bool, err error) {
	found = make([]bool, len(tr.Rows))
	for start := 0; start < len(tr.Rows); start += batchSize {
		var parts []string
		for i := start; i < min(start+batchSize, len(tr.Rows)); i++ {
			where, err := match("t", tr.Table, tr.Rows[i])
			if err != nil {
				return nil, err
			}
			parts = append(parts, "(SELECT "+strconv.Itoa(i)+" FROM DUAL WHERE EXISTS (SELECT 1 FROM "+
				schema.QuoteIdent(tr.Table.Name)+" t WHERE "+where+"))")
		}
		if err := t.numbers(ctx, strings.Join(parts, " UNION ALL "), func(i int) { found[i] = true }); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (t *Target) numbers(ctx context.Context, text string, each func(int)) (err error) {
	rows, err := t.conn.QueryContext(ctx, text)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return err
		}
		each(n)
	}
	return rows.Err()
}

// match returns the condition that finds a row by its key. A row of a table
// without a key is found by all of its values. alias is the name of the table in
// the query.
func match(alias string, t *schema.Table, row schema.Row) (string, error) {
	cols := t.Key
	if len(cols) == 0 {
		for i, c := range t.Columns {
			if !c.Generated && c.Kind != schema.KindJSON && c.Kind != schema.KindGeometry && c.Kind != schema.KindFloat {
				cols = append(cols, i)
			}
		}
	}
	if len(cols) == 0 {
		return "FALSE", nil
	}
	return equal(alias, t, cols, row)
}

// equal returns the condition that a row has the given values in some columns.
func equal(alias string, t *schema.Table, cols []int, row schema.Row) (string, error) {
	parts := make([]string, len(cols))
	for i, c := range cols {
		lit, err := dump.Literal(t.Columns[c].Kind, row[c])
		if err != nil {
			return "", fmt.Errorf("%s.%s: %w", t.Name, t.Columns[c].Name, err)
		}
		parts[i] = alias + "." + schema.QuoteIdent(t.Columns[c].Name) + " <=> " + lit
	}
	return strings.Join(parts, " AND "), nil
}

// ErrCommitUnknown means that the answer to COMMIT was lost or was an error, so
// the rows can be there or not.
var ErrCommitUnknown = errors.New("the commit was not confirmed, so it is not known whether the rows are there")

const commitTimeout = 30 * time.Second

// Load writes the slice in one transaction and returns what it has done. After any
// error except ErrCommitUnknown its rows are rolled back. That does not cover the
// next automatic ids, and what triggers wrote to tables without transactions.
func (t *Target) Load(ctx context.Context, res *slice.Result, plan *Plan, existing Existing, declared []*schema.Relation) (done Counts, err error) {
	if plan.Existing > 0 && existing != Skip && existing != Replace {
		return done, errors.New("rows with the same key exist already")
	}
	if _, err := t.conn.ExecContext(ctx, "START TRANSACTION"); err != nil {
		return done, t.clean(err)
	}
	defer func() {
		if err != nil && !errors.Is(err, ErrCommitUnknown) {
			// ctx may be done. If this fails as well, closing the connection rolls back.
			_, _ = t.conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()
	// The user may have thought for a while since the first check.
	if err := t.CheckReferences(ctx, res, plan, existing, declared); err != nil {
		return done, err
	}
	for _, tr := range res.Tables {
		var fresh []schema.Row
		for i, row := range tr.Rows {
			switch {
			case !plan.existing[tr.Table][i]:
				fresh = append(fresh, row)
			case existing == Replace && replaceable(tr.Table):
				if err := t.update(ctx, tr.Table, row); err != nil {
					return done, fmt.Errorf("replace a row in %s: %w", tr.Table.Name, t.clean(err))
				}
				done.Replaced++
			default:
				done.Kept++
			}
		}
		err := dump.Inserts(tr.Table, fresh, func(statement string) error {
			_, err := t.conn.ExecContext(ctx, statement)
			return err
		})
		if err != nil {
			return done, fmt.Errorf("insert into %s: %w", tr.Table.Name, t.clean(err))
		}
		done.New += len(fresh)
	}
	if err := ctx.Err(); err != nil {
		return done, err
	}
	// Ctrl+C must not cut the connection between COMMIT and its answer.
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if _, err := t.conn.ExecContext(commit, "COMMIT"); err != nil {
		return done, fmt.Errorf("%w (%w)", ErrCommitUnknown, t.clean(err))
	}
	return done, nil
}

// update overwrites a row in place. REPLACE would delete it first, and with it
// the rows that depend on it.
func (t *Target) update(ctx context.Context, table *schema.Table, row schema.Row) error {
	var set []string
	for _, i := range updated(table) {
		lit, err := dump.Literal(table.Columns[i].Kind, row[i])
		if err != nil {
			return err
		}
		set = append(set, "t."+schema.QuoteIdent(table.Columns[i].Name)+" = "+lit)
	}
	where, err := match("t", table, row)
	if err != nil {
		return err
	}
	_, err = t.conn.ExecContext(ctx, "UPDATE "+schema.QuoteIdent(table.Name)+" t SET "+strings.Join(set, ", ")+" WHERE "+where)
	return err
}

// What the user can do about common errors. The messages of MySQL can contain
// data, so they are not shown.
var explained = map[uint16]string{
	1044: "access denied for the database",
	1045: "access denied for the user",
	1049: "the database does not exist, create it and run your migrations",
	1062: "another row has the same unique value",
	1142: "the user may not do this, it needs SELECT, INSERT and UPDATE",
	1290: "the server is read-only",
	1364: "a column that only the local table has needs a value, run your migrations",
	1406: "a value is too long for the local column, run your migrations",
	3819: "a CHECK constraint of the local table refuses a row",
}

func (t *Target) clean(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		if text, ok := explained[me.Number]; ok {
			return fmt.Errorf("%s (MySQL error %d)", text, me.Number)
		}
		return fmt.Errorf("MySQL error %d, message hidden because it may contain data", me.Number)
	}
	if t.password != "" && strings.Contains(err.Error(), t.password) {
		return errors.New(strings.ReplaceAll(err.Error(), t.password, "***"))
	}
	return err
}
