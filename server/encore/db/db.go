// Package db is the PostgreSQL storage of the Encore servers: a connection pool, write transactions, and the numbered migrations of the
// server's own schema (carried over from the FH3MP server's internal/db).
//
// Layout of the database. Each title server's tables live in a schema of their own (FM6: "fm6"). The content catalogue (designs, vinyl groups,
// tunes, photos) is shared with the Forza Horizon 2 server and lives in "public", where that server's migrations own it; statements here name
// tables without a schema and rely on the search path "<own schema>, public". This package never creates or alters a table outside its own
// schema.
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

const (
	// DefaultSchema holds this server's own tables.
	DefaultSchema = "encore"

	// WriteLock is the advisory lock a write transaction takes. It is the Forza Horizon 2 server's key (its db.AdvisoryLock): both servers
	// write the shared content tables, and that server's stores are written for one writer at a time.
	WriteLock = 7240001
	// migrateLock serialises schema migration of this server's schema between processes.
	migrateLock = 7340002

	poolSize         = 10
	statementTimeout = 30 * time.Second
	slowQuery        = time.Second
	slowTx           = 2 * time.Second
)

var schemaName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Row is a result row that answers by column name (case-insensitive) or position.
type Row struct {
	names []string
	idx   map[string]int
	Vals  []any
}

// Keys lists the column names.
func (r *Row) Keys() []string { return r.names }

// Any returns a column value; it panics on a column the query did not return (a programming error).
func (r *Row) Any(name string) any {
	i, ok := r.idx[strings.ToLower(name)]
	if !ok {
		panic("db: no column " + name)
	}
	return r.Vals[i]
}

// Int is an integer column (NULL = 0).
func (r *Row) Int(name string) int64 { return toInt(r.Any(name)) }

// IntAt is the i-th column as an integer.
func (r *Row) IntAt(i int) int64 { return toInt(r.Vals[i]) }

// Float is a float column (NULL = 0).
func (r *Row) Float(name string) float64 { return toFloat(r.Any(name)) }

// Str is a text column (NULL = "").
func (r *Row) Str(name string) string { return toStr(r.Any(name)) }

// StrAt is the i-th column as text.
func (r *Row) StrAt(i int) string { return toStr(r.Vals[i]) }

// Bytes is a bytea column (NULL = nil).
func (r *Row) Bytes(name string) []byte { b, _ := r.Any(name).([]byte); return b }

// Bool is a boolean column (NULL = false).
func (r *Row) Bool(name string) bool { b, _ := r.Any(name).(bool); return b }

// Time is a timestamp column (NULL = the zero time).
func (r *Row) Time(name string) time.Time { t, _ := r.Any(name).(time.Time); return t }

// IsNull reports a NULL column.
func (r *Row) IsNull(name string) bool { return r.Any(name) == nil }

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	}
	return 0
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	return ""
}

// DB is the pooled database.
type DB struct {
	Schema string // this server's own schema
	Where  string // the connection, without the password, for log lines
	pool   *pgxpool.Pool
}

// describe renders a connection string for log lines, without the password.
func describe(cfg *pgx.ConnConfig) string {
	var parts []string
	if cfg.Database != "" {
		parts = append(parts, "dbname="+cfg.Database)
	}
	if cfg.Host != "" {
		parts = append(parts, "host="+cfg.Host)
	}
	if cfg.Port != 0 {
		parts = append(parts, fmt.Sprintf("port=%d", cfg.Port))
	}
	if cfg.User != "" {
		parts = append(parts, "user="+cfg.User)
	}
	if len(parts) == 0 {
		return "(default connection)"
	}
	return strings.Join(parts, " ")
}

// Open connects, creates this server's schema if it is missing and brings it to the newest migration. dsn "" reads ENCORE_PG_DSN; schema "" is
// DefaultSchema.
func Open(dsn, schema string) (*DB, error) {
	if dsn == "" {
		dsn = os.Getenv("ENCORE_PG_DSN")
	}
	if dsn == "" {
		return nil, errors.New("db: no connection string (ENCORE_PG_DSN)")
	}
	if schema == "" {
		schema = DefaultSchema
	}
	if !schemaName.MatchString(schema) {
		return nil, fmt.Errorf("db: schema name %q is not a plain lower-case identifier", schema)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("db: connection string: %w", err)
	}
	cfg.MaxConns = poolSize
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	cfg.ConnConfig.RuntimeParams["TimeZone"] = "UTC"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(statementTimeout.Milliseconds())
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "60000"
	cfg.ConnConfig.RuntimeParams["application_name"] = "encore"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	d := &DB{Schema: schema, Where: describe(cfg.ConnConfig), pool: pool}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: %s: %w", d.Where, err)
	}
	if err := d.migrate(); err != nil {
		pool.Close()
		return nil, err
	}
	return d, nil
}

// Close closes every pooled connection.
func (d *DB) Close() { d.pool.Close() }

func convert(v any) any {
	switch x := v.(type) {
	case pgtype.Numeric:
		if !x.Valid {
			return nil
		}
		f, err := x.Float64Value()
		if err != nil {
			return float64(0)
		}
		return f.Float64
	case *big.Int:
		return x.Int64()
	}
	return v
}

func collect(rows pgx.Rows) ([]Row, error) {
	defer rows.Close()
	fds := rows.FieldDescriptions()
	names := make([]string, len(fds))
	idx := make(map[string]int, len(fds))
	for i, f := range fds {
		names[i] = f.Name
		idx[strings.ToLower(f.Name)] = i
	}
	var out []Row
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		for i := range vals {
			vals[i] = convert(vals[i])
		}
		out = append(out, Row{names: names, idx: idx, Vals: vals})
	}
	return out, rows.Err()
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

var spaces = regexp.MustCompile(`\s+`)

func head(sql string) string {
	s := strings.TrimSpace(spaces.ReplaceAllString(sql, " "))
	if len(s) > 110 {
		s = s[:110]
	}
	return s
}

func query(q queryer, sql string, args []any) ([]Row, error) {
	started := time.Now()
	rows, err := q.Query(context.Background(), sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := collect(rows)
	if took := time.Since(started); err == nil && took > slowQuery {
		log.Printf("db: slow query %.1f s: %s", took.Seconds(), head(sql))
	}
	return out, err
}

// Query runs a statement that returns rows (SELECT, or a write with RETURNING) outside a transaction.
func (d *DB) Query(sql string, args ...any) ([]Row, error) { return query(d.pool, sql, args) }

// One is Query for the first row (nil = none).
func (d *DB) One(sql string, args ...any) (*Row, error) {
	rows, err := d.Query(sql, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Tx is the handle of a write transaction.
type Tx struct{ tx pgx.Tx }

// Exec runs a statement and returns the number of rows it affected.
func (t *Tx) Exec(sql string, args ...any) (int64, error) {
	tag, err := t.tx.Exec(context.Background(), sql, args...)
	return tag.RowsAffected(), err
}

// Query runs a statement that returns rows.
func (t *Tx) Query(sql string, args ...any) ([]Row, error) { return query(t.tx, sql, args) }

// One is Query for the first row (nil = none).
func (t *Tx) One(sql string, args ...any) (*Row, error) {
	rows, err := t.Query(sql, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Do runs fn as a write transaction: COMMIT when fn returns nil, ROLLBACK when it fails or panics. Writers are serialised by WriteLock, across
// this server and the Forza Horizon 2 server, so fn can read and then write without another writer in between. Every write goes through Do.
func (d *DB) Do(fn func(*Tx) error) (err error) {
	ctx := context.Background()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			tx.Rollback(ctx)
		}
	}()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(WriteLock)); err != nil {
		return err
	}
	got := time.Now()
	if err := fn(&Tx{tx}); err != nil {
		return err
	}
	err = tx.Commit(ctx)
	done = true
	if held := time.Since(got); held > slowTx {
		log.Printf("db: a write transaction held the write lock for %.1f s; every other writer waited", held.Seconds())
	}
	return err
}

// ---- schema ----

var stmtComment = regexp.MustCompile(`--.*$`)

// Statements splits a migration script into statements: `--` comments dropped, then split on `;`. Migration scripts therefore hold no `;` or
// `--` inside string literals.
func Statements(script string) []string {
	lines := strings.Split(script, "\n")
	for i, ln := range lines {
		lines[i] = stmtComment.ReplaceAllString(strings.TrimRight(ln, "\r"), "")
	}
	var out []string
	for _, part := range strings.Split(strings.Join(lines, "\n"), ";") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Migrations lists the embedded migration scripts in order; script i brings the schema to version i+1.
func Migrations() []string {
	entries, _ := migrationFS.ReadDir("migrations")
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		b, _ := migrationFS.ReadFile("migrations/" + n)
		out[i] = string(b)
	}
	return out
}

// migrate creates the schema and applies the migrations it has not seen, in one transaction: a failed step leaves the schema as it was.
func (d *DB) migrate() error {
	started := time.Now()
	ctx := context.Background()
	migs := Migrations()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// migrations may run longer than a request statement
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 0"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(migrateLock)); err != nil {
		return err
	}
	schema := pgx.Identifier{d.Schema}.Sanitize()
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+schema); err != nil {
		return fmt.Errorf("db: schema %s on %s: %w", d.Schema, d.Where, err)
	}
	versionTable := schema + ".schema_version"
	if _, err := tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+versionTable+" (version BIGINT NOT NULL)"); err != nil {
		return err
	}
	version, known := 0, false
	var v int64
	switch err := tx.QueryRow(ctx, "SELECT version FROM "+versionTable).Scan(&v); {
	case err == nil:
		version, known = int(v), true
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	if version > len(migs) {
		return fmt.Errorf("db: schema %s on %s is v%d, this build only knows v%d", d.Schema, d.Where, version, len(migs))
	}
	for i := version; i < len(migs); i++ {
		for _, stmt := range Statements(migs[i]) {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("db: migration %d: %w", i+1, err)
			}
		}
	}
	if !known {
		_, err = tx.Exec(ctx, "INSERT INTO "+versionTable+" (version) VALUES ($1)", len(migs))
	} else if version < len(migs) {
		_, err = tx.Exec(ctx, "UPDATE "+versionTable+" SET version=$1", len(migs))
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if version < len(migs) {
		log.Printf("db: schema %s migrated from v%d to v%d (%.1f s) on %s", d.Schema, version, len(migs), time.Since(started).Seconds(), d.Where)
	}
	return nil
}

// Version is the migration number the schema is at.
func (d *DB) Version() (int, error) {
	r, err := d.One("SELECT version FROM " + pgx.Identifier{d.Schema}.Sanitize() + ".schema_version")
	if err != nil || r == nil {
		return 0, err
	}
	return int(r.IntAt(0)), nil
}
