// Package source reads a MySQL database inside one read-only snapshot.
package source

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/itsumeshp/rowpull/internal/schema"
	"github.com/itsumeshp/rowpull/internal/slice"
)

// batchSize is the number of keys looked up by one query.
const batchSize = 100

// maxPlaceholders is the MySQL limit for one prepared statement.
const maxPlaceholders = 65535

// Snapshot is a connection with an open REPEATABLE READ, READ ONLY transaction.
type Snapshot struct {
	db       *sql.DB
	conn     *sql.Conn
	database string
	password string
	network  string
	address  string
	queries  int
	readable map[*schema.Table]bool
}

// Open connects and starts the snapshot. Errors never contain the password.
func Open(ctx context.Context, dsn string) (*Snapshot, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		// The parser error may quote parts of the DSN.
		return nil, errors.New("invalid DSN, expected user:password@tcp(host:port)/database")
	}
	if cfg.DBName == "" {
		return nil, errors.New("the DSN has no database name, expected user:password@tcp(host:port)/database")
	}
	// Exact values depend on these, so they override whatever the DSN says.
	cfg.ParseTime = false
	cfg.InterpolateParams = false
	cfg.MultiStatements = false
	cfg.AllowAllFiles = false
	cfg.Collation = ""
	if err := cfg.Apply(mysql.Charset("utf8mb4", "")); err != nil {
		return nil, errors.New("cannot set the connection charset")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("invalid DSN options")
	}
	s := &Snapshot{db: sql.OpenDB(connector), database: cfg.DBName, password: cfg.Passwd, network: cfg.Net, address: cfg.Addr, readable: map[*schema.Table]bool{}}
	if err := s.begin(ctx); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("cannot connect to MySQL at %s: %w", cfg.Addr, s.clean(err))
	}
	return s, nil
}

func (s *Snapshot) begin(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	s.conn = conn
	for _, stmt := range []string{
		"SET SESSION sql_mode = '', time_zone = '+00:00'",
		"SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ",
		"START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// Close ends the transaction by closing the connection. Nothing was written,
// so there is nothing to commit.
func (s *Snapshot) Close() error {
	var err error
	if s.conn != nil {
		err = s.conn.Close()
	}
	return errors.Join(err, s.db.Close())
}

// Address returns the network and the address of the server.
func (s *Snapshot) Address() (network, address string) { return s.network, s.address }

// Queries returns the number of row lookups sent so far.
func (s *Snapshot) Queries() int { return s.queries }

// Identity says which database this is, for a comparison with another one.
type Identity struct {
	Server   string // The server_uuid.
	Database string
	History  string // The executed GTID set, which names the servers it came from.
}

// Identity reads the identity of the source.
func (s *Snapshot) Identity(ctx context.Context) (Identity, error) {
	id, err := ReadIdentity(ctx, s.conn)
	if err != nil {
		return id, s.clean(err)
	}
	return id, nil
}

// Database returns the name that the server gives the connected database, and whether
// it ignores the case of such names.
func (s *Snapshot) Database(ctx context.Context) (name string, foldCase bool, err error) {
	var lower int
	if err := s.conn.QueryRowContext(ctx, "SELECT DATABASE(), @@lower_case_table_names").Scan(&name, &lower); err != nil {
		return "", false, s.clean(err)
	}
	return name, lower != 0, nil
}

// ReadIdentity reads the identity behind a connection.
func ReadIdentity(ctx context.Context, conn *sql.Conn) (Identity, error) {
	var id Identity
	var database sql.NullString
	err := conn.QueryRowContext(ctx, "SELECT @@server_uuid, DATABASE(), @@global.gtid_executed").Scan(&id.Server, &database, &id.History)
	id.Database = database.String
	return id, err
}

// Schema loads the schema of the connected database.
func (s *Snapshot) Schema(ctx context.Context) (*schema.Schema, error) {
	sc, err := schema.Load(ctx, s.conn, s.database)
	if err != nil {
		return nil, s.clean(err)
	}
	return sc, nil
}

// Fetch implements slice.Fetcher.
func (s *Snapshot) Fetch(ctx context.Context, q slice.Query) ([][]schema.Row, error) {
	if err := s.checkReadable(ctx, q.Table); err != nil {
		return nil, s.clean(err)
	}
	out := make([][]schema.Row, len(q.Keys))
	size := min(batchSize, max(1, maxPlaceholders/(len(q.Cols)+len(q.TypeValues)+1)))
	for start := 0; start < len(q.Keys); start += size {
		end := min(start+size, len(q.Keys))
		text, args, err := buildQuery(q, start, end)
		if err != nil {
			return nil, err
		}
		if text == "" {
			continue
		}
		if err := s.run(ctx, q.Table, text, args, out); err != nil {
			return nil, s.clean(err)
		}
	}
	return out, nil
}

// checkReadable fails when the user can read only some columns of a table.
// information_schema leaves the other columns out, so without this check they
// would be missing from the slice without any sign of it.
func (s *Snapshot) checkReadable(ctx context.Context, t *schema.Table) error {
	if s.readable[t] {
		return nil
	}
	rows, err := s.conn.QueryContext(ctx, "SELECT * FROM "+schema.QuoteIdent(t.Name)+" LIMIT 0")
	if err != nil {
		return fmt.Errorf("every column must be readable: %w", err)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	s.readable[t] = true
	return nil
}

func (s *Snapshot) run(ctx context.Context, t *schema.Table, text string, args []any, out [][]schema.Row) (err error) {
	s.queries++
	rows, err := s.conn.QueryContext(ctx, text, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var key int
	raw := make([]sql.RawBytes, len(t.Columns)+len(t.Derived))
	dest := make([]any, 0, len(raw)+1)
	dest = append(dest, &key)
	for i := range raw {
		dest = append(dest, &raw[i])
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if key < 0 || key >= len(out) {
			return fmt.Errorf("unexpected key number %d", key)
		}
		row := make(schema.Row, len(raw))
		for i, b := range raw {
			if b != nil {
				row[i] = schema.Text(string(b))
			}
		}
		out[key] = append(out[key], row)
	}
	return rows.Err()
}

// buildQuery makes one SELECT per key and joins them with UNION ALL. Each
// SELECT returns the key number first. This keeps the comparison rules (for
// example collations) in MySQL, allows a limit per key, and still needs only
// one round trip per batch.
func buildQuery(q slice.Query, start, end int) (string, []any, error) {
	t := q.Table
	var exprs strings.Builder
	for _, c := range t.Columns {
		e, err := selectExpr(t, c)
		if err != nil {
			return "", nil, err
		}
		exprs.WriteString(", ")
		exprs.WriteString(e)
	}
	for _, e := range t.Derived {
		exprs.WriteString(", ")
		exprs.WriteString(e)
	}
	where := make([]string, 0, len(q.Cols)+1)
	for _, c := range q.Cols {
		where = append(where, columnRef(t.Columns[c])+" = "+placeholder(t.Columns[c]))
	}
	if len(q.TypeValues) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(q.TypeValues)), ", ")
		where = append(where, columnRef(t.Columns[q.TypeCol])+" IN ("+marks+")")
	}
	tail := " FROM " + schema.QuoteIdent(t.Name) + " AS t WHERE " + strings.Join(where, " AND ")
	if q.Limit > 0 {
		if order := orderBy(t); order != "" {
			tail += " ORDER BY " + order
		}
		tail += " LIMIT " + strconv.Itoa(q.Limit)
	}

	var parts []string
	var args []any
	for i := start; i < end; i++ {
		bound, ok := bindKey(t, q.Cols, q.Keys[i])
		if !ok {
			continue // The value cannot exist in this column, so nothing matches.
		}
		args = append(args, bound...)
		for _, v := range q.TypeValues {
			args = append(args, v)
		}
		parts = append(parts, "(SELECT "+strconv.Itoa(i)+exprs.String()+tail+")")
	}
	return strings.Join(parts, " UNION ALL "), args, nil
}

func columnRef(c schema.Column) string { return "t." + schema.QuoteIdent(c.Name) }

// selectExpr returns the expression that reads a column without losing data.
func selectExpr(t *schema.Table, c schema.Column) (string, error) {
	ref := columnRef(c)
	switch c.Kind {
	case schema.KindUnsupported:
		return "", fmt.Errorf("column %s.%s has type %s, which is not supported", t.Name, c.Name, c.DataType)
	case schema.KindFloat:
		return ref + " * 1e0", nil // FLOAT alone is shown with 6 digits only.
	case schema.KindBit:
		return "CAST(" + ref + " AS UNSIGNED)", nil
	default:
		return ref, nil
	}
}

func placeholder(c schema.Column) string {
	switch c.Kind {
	case schema.KindBinary:
		return "UNHEX(?)" // Keeps bytes away from charset handling.
	case schema.KindDecimal:
		// A plain string would be compared as an inexact double.
		return fmt.Sprintf("CAST(? AS DECIMAL(%d,%d))", c.Precision, c.Scale)
	default:
		return "?"
	}
}

func bindKey(t *schema.Table, cols []int, key []schema.Value) ([]any, bool) {
	args := make([]any, len(cols))
	for i, c := range cols {
		v, ok := bind(t.Columns[c], key[i])
		if !ok {
			return nil, false
		}
		args[i] = v
	}
	return args, true
}

// bind converts a value to a driver argument of the right type. It returns
// false when the column cannot hold the value.
func bind(c schema.Column, v schema.Value) (any, bool) {
	if !v.Valid {
		return nil, false
	}
	switch c.Kind {
	case schema.KindInt, schema.KindBit:
		n, ok := new(big.Int).SetString(v.Data, 10)
		switch {
		case !ok:
			return nil, false
		case n.IsInt64():
			return n.Int64(), true
		case n.IsUint64():
			return n.Uint64(), true
		}
		return nil, false
	case schema.KindFloat:
		f, err := strconv.ParseFloat(v.Data, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case schema.KindDecimal:
		r, ok := new(big.Rat).SetString(v.Data)
		if !ok {
			return nil, false
		}
		// CAST would round or clamp a value that does not fit.
		text := r.FloatString(c.Scale)
		back, ok := new(big.Rat).SetString(text)
		whole := strings.TrimLeft(strings.TrimPrefix(strings.SplitN(text, ".", 2)[0], "-"), "0")
		return text, ok && back.Cmp(r) == 0 && len(whole) <= c.Precision-c.Scale
	case schema.KindBinary:
		return fmt.Sprintf("%X", v.Data), true
	case schema.KindString, schema.KindTemporal:
		return v.Data, true
	default:
		return nil, false // JSON and spatial columns cannot be keys.
	}
}

// orderBy makes a limited read repeatable.
func orderBy(t *schema.Table) string {
	cols := t.Key
	if t.KeySource == schema.KeyNone {
		cols = nil
		for i, c := range t.Columns {
			if c.Kind != schema.KindJSON && c.Kind != schema.KindGeometry {
				cols = append(cols, i)
			}
		}
	}
	refs := make([]string, len(cols))
	for i, c := range cols {
		refs[i] = columnRef(t.Columns[c])
	}
	return strings.Join(refs, ", ")
}

// Messages of these errors describe access, names or connections only.
var safeErrors = map[uint16]bool{
	1040: true, // Too many connections.
	1044: true, // Access denied for the database.
	1045: true, // Access denied for the user.
	1049: true, // Unknown database.
	1054: true, // Unknown column.
	1129: true, // Host is blocked.
	1130: true, // Host is not allowed.
	1142: true, // Command denied on the table.
	1143: true, // Command denied on the column.
	1146: true, // Table does not exist.
	1317: true, // Query interrupted.
	3024: true, // Query time limit exceeded.
}

// clean removes anything from an error that could show data or the password.
func (s *Snapshot) clean(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) && !safeErrors[me.Number] {
		return fmt.Errorf("MySQL error %d (SQLSTATE %s), message hidden because it may contain data", me.Number, me.SQLState[:])
	}
	if s.password != "" && strings.Contains(err.Error(), s.password) {
		return errors.New(strings.ReplaceAll(err.Error(), s.password, "***"))
	}
	return err
}
