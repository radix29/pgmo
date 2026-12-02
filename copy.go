package pgmo

// copy.go is COPY: loading rows into a table and exporting a table or a
// query's result through COPY's FROM STDIN and TO STDOUT — PostgreSQL's
// counterpart of SQL Server's bulk copy (gosmo's BulkInsert) and of psql's
// \copy. P6.7.
//
// Rows from Go (CopyFrom) are converted by the column's converter
// (CopyColumn.Text, copy_value.go) and sent in COPY's text format; data
// already in a COPY format — a CSV file — streams as it is
// (CopyFromReader). Export (CopyTo, CopyQueryTo) writes the server's COPY
// output, in the format asked for, to an io.Writer.
//
// Each COPY runs in a transaction of its own on one session of the
// database's pool — a savepoint inside InTransaction — through the session's
// COPY sub-protocol (copyIn, copyOut in statement.go). A load is one
// statement: a value the server refuses, a row source's error or a
// cancelled context stores nothing.
//
// Not offered: the options newer than 15 — DEFAULT (16), ON_ERROR,
// LOG_VERBOSITY and FORCE_NOT_NULL/FORCE_NULL * (17), REJECT_LIMIT (18) —
// and COPY to or from a server file or program, which reads and writes the
// server's filesystem (pgmo OPEN-THREADS.md).

import (
	"context"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"

	"github.com/radix29/pgmo/pgsql"
)

// CopyTarget is the table a COPY loads or exports: Schema and Table are
// required, matched exactly; Columns are the columns in the order the data
// holds them — none means every column, but the generated ones on a load.
type CopyTarget struct {
	Schema, Table string
	Columns       []string
}

// CopyFormat is COPY's FORMAT.
type CopyFormat string

const (
	CopyText   CopyFormat = "text"   // tab-separated, backslash escapes, \N for NULL; the server's default
	CopyCSV    CopyFormat = "csv"    // comma-separated values
	CopyBinary CopyFormat = "binary" // PostgreSQL's binary COPY format
)

// CopyOptions are COPY's options for data in a COPY format: what
// CopyFromReader reads and CopyTo writes. An empty field is the server's
// default for the format; every option is sent only when set.
type CopyOptions struct {
	// Format is the data's format; empty is text.
	Format CopyFormat

	// Header is a header line of column names: written on export, skipped
	// on a load. Text and CSV.
	Header bool

	// Delimiter is the one-byte column separator: tab for text, comma for
	// CSV. Null is the text standing for NULL — \N for text, an unquoted
	// empty string for CSV — nil for the default. Text and CSV.
	Delimiter string
	Null      *string

	// Quote and Escape are CSV's quote character (") and the character
	// escaping a quote inside a quoted value (the quote itself).
	Quote, Escape string

	// ForceQuote quotes every non-NULL value of these columns on export,
	// ForceQuoteAll of every column. CSV only.
	ForceQuote    []string
	ForceQuoteAll bool

	// ForceNotNull reads an unquoted empty value of these columns as an
	// empty string, not NULL, on a load; ForceNull reads a quoted one that
	// matches Null as NULL. CSV only.
	ForceNotNull, ForceNull []string

	// Encoding is the data's character encoding ("LATIN1", "WIN1252"); empty
	// is the session's, UTF8. Text and CSV.
	Encoding string

	// Freeze loads the rows already frozen, as VACUUM FREEZE would leave
	// them; the table must have been created or truncated in the current
	// transaction (InTransaction), which the server checks.
	Freeze bool
}

// copyDirection is the way a COPY runs, for the options only one takes.
type copyDirection int

const (
	copyLoad copyDirection = iota
	copyExport
)

// clause is o as COPY's parenthesised option list, or "" for none, or the
// refusal of options that do not fit dir or the format. op names the
// operation in the error. The server refuses the rest itself: a delimiter
// longer than a byte, a quote equal to the delimiter.
func (o CopyOptions) clause(dir copyDirection, op string) (string, error) {
	csv := o.Format == CopyCSV
	switch o.Format {
	case "", CopyText, CopyCSV:
	case CopyBinary:
		if o.Header || o.Delimiter != "" || o.Null != nil || o.Encoding != "" {
			return "", invalidf("pgmo: %s: Header, Delimiter, Null and Encoding are not for the binary format", op)
		}
	default:
		return "", invalidf("pgmo: %s: unknown Format %q: want text, csv or binary", op, string(o.Format))
	}
	if !csv && (o.Quote != "" || o.Escape != "" || len(o.ForceQuote) > 0 || o.ForceQuoteAll || len(o.ForceNotNull) > 0 || len(o.ForceNull) > 0) {
		return "", invalidf("pgmo: %s: Quote, Escape, ForceQuote, ForceNotNull and ForceNull need Format csv", op)
	}
	if dir == copyLoad && (len(o.ForceQuote) > 0 || o.ForceQuoteAll) {
		return "", invalidf("pgmo: %s: ForceQuote is for an export, not a load", op)
	}
	if dir == copyExport && (len(o.ForceNotNull) > 0 || len(o.ForceNull) > 0 || o.Freeze) {
		return "", invalidf("pgmo: %s: ForceNotNull, ForceNull and Freeze are for a load, not an export", op)
	}
	if len(o.ForceQuote) > 0 && o.ForceQuoteAll {
		return "", invalidf("pgmo: %s: ForceQuote and ForceQuoteAll are one or the other", op)
	}

	var opts []string
	add := func(s string) { opts = append(opts, s) }
	if o.Format != "" {
		add("FORMAT " + string(o.Format))
	}
	if o.Header {
		add("HEADER true")
	}
	if o.Delimiter != "" {
		add("DELIMITER " + pgsql.QuoteLiteral(o.Delimiter))
	}
	if o.Null != nil {
		add("NULL " + pgsql.QuoteLiteral(*o.Null))
	}
	if o.Quote != "" {
		add("QUOTE " + pgsql.QuoteLiteral(o.Quote))
	}
	if o.Escape != "" {
		add("ESCAPE " + pgsql.QuoteLiteral(o.Escape))
	}
	if o.ForceQuoteAll {
		add("FORCE_QUOTE *")
	}
	if len(o.ForceQuote) > 0 {
		add("FORCE_QUOTE " + quotedList(o.ForceQuote))
	}
	if len(o.ForceNotNull) > 0 {
		add("FORCE_NOT_NULL " + quotedList(o.ForceNotNull))
	}
	if len(o.ForceNull) > 0 {
		add("FORCE_NULL " + quotedList(o.ForceNull))
	}
	if o.Encoding != "" {
		add("ENCODING " + pgsql.QuoteLiteral(o.Encoding))
	}
	if o.Freeze {
		add("FREEZE true")
	}
	if len(opts) == 0 {
		return "", nil
	}
	return " (" + strings.Join(opts, ", ") + ")", nil
}

// quotedList is names quoted and parenthesised: ("a", "B").
func quotedList(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = pgsql.QuoteIdent(n)
	}
	return "(" + strings.Join(q, ", ") + ")"
}

// check refuses a target without a schema or table, or with an empty column
// name, before anything is sent; op names the operation.
func (t CopyTarget) check(op string) error {
	if t.Schema == "" || t.Table == "" {
		return invalidf("pgmo: %s: the target needs a schema and a table", op)
	}
	for _, c := range t.Columns {
		if c == "" {
			return invalidf("pgmo: %s: an empty column name", op)
		}
	}
	return nil
}

// name is the target's qualified name, for a statement and a message.
func (t CopyTarget) name() string { return pgsql.QualifiedName(t.Schema, t.Table) }

// copyColumnsSQL reads a relation's live columns in order, with each
// column's type through any domains to its base: the recursive part unwraps
// one domain level per step, and the base is the step whose type is no
// domain.
const copyColumnsSQL = `WITH RECURSIVE col AS (
  SELECT a.attnum, a.attname, a.atttypid, a.attgenerated <> '' AS generated,
         pg_catalog.format_type(a.atttypid, a.atttypmod) AS type_name, a.attnotnull
  FROM pg_catalog.pg_attribute a
  JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
), base (attnum, typ) AS (
  SELECT attnum, atttypid FROM col
  UNION ALL
  SELECT b.attnum, t.typbasetype FROM base b JOIN pg_catalog.pg_type t ON t.oid = b.typ WHERE t.typtype = 'd'
)
SELECT col.attname, col.type_name, b.typ, col.generated, col.attnotnull
FROM col
JOIN base b ON b.attnum = col.attnum
JOIN pg_catalog.pg_type t ON t.oid = b.typ AND t.typtype <> 'd'
ORDER BY col.attnum`

// CopyColumns reads the columns a load into target writes, in the order its
// rows give them: target.Columns, each matched exactly, or with none every
// column but the generated ones, in the table's order. Each comes with the
// converter its values go through (CopyColumn.Text), which a caller can
// run on its own to check values before a load.
//
// A target that does not exist (or has no columns) is ErrNotFound, and so
// is a named column it does not have.
func (d *Database) CopyColumns(ctx context.Context, target CopyTarget) ([]CopyColumn, error) {
	op := fmt.Sprintf("copy columns of %s in database %q", target.name(), d.Name)
	if err := target.check(op); err != nil {
		return nil, err
	}
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return nil, err
	}
	ctx, release := d.server.bound(ctx)
	defer release()
	return copyColumns(ctx, q, target, op)
}

// copyColumns is CopyColumns on q.
func copyColumns(ctx context.Context, q Querier, target CopyTarget, op string) ([]CopyColumn, error) {
	all, err := scanRows(ctx, q, op, func(scan func(...any) error) (CopyColumn, error) {
		var c CopyColumn
		err := scan(&c.Name, &c.Type, &c.BaseTypeOID, &c.Generated, &c.NotNull)
		return c, err
	}, copyColumnsSQL, target.Schema, target.Table)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, notFoundf("pgmo: %s: no such table, or it has no columns", op)
	}
	if len(target.Columns) == 0 {
		var out []CopyColumn
		for _, c := range all {
			if !c.Generated {
				out = append(out, c)
			}
		}
		return out, nil
	}
	out := make([]CopyColumn, len(target.Columns))
	for i, name := range target.Columns {
		c, err := matchName(all, name, func(c CopyColumn) string { return c.Name })
		if err != nil {
			return nil, notFoundf("pgmo: %s: no column %s", op, pgsql.QuoteIdent(name))
		}
		out[i] = c
	}
	return out, nil
}

// SliceRows adapts rows held in memory to the sequence CopyFrom reads.
func SliceRows(rows [][]any) iter.Seq2[[]any, error] {
	return func(yield func([]any, error) bool) {
		for _, r := range rows {
			if !yield(r, nil) {
				return
			}
		}
	}
}

// CopyFrom loads rows into target with COPY … FROM STDIN and returns the
// number of rows stored. Each row holds one value per column, in the order
// of CopyColumns(target) — target.Columns, or every column but the
// generated ones; a nil value is NULL.
//
// Each value goes through its column's converter (CopyColumn.Text): a value
// it refuses ends the load with a *CopyValueError naming the row (1-based)
// and column, before the row is sent. The rest go to the server as COPY
// text, which it parses as each column's type — any type, an enum or an
// extension's included — and a value it refuses fails the load with its
// *pgconn.PgError, whose Where names the row and column ("COPY t, line 3,
// column a: …").
//
// The load is one statement in a transaction of its own (a savepoint inside
// InTransaction): any failure — a refused value, rows yielding an error
// (returned wrapped), a row of the wrong length, ctx ending — stores
// nothing, and the count is 0. rows is consumed on another goroutine.
//
// Under WithScript it is refused with ErrUnsupported before anything is
// sent: the rows are a data stream, not SQL a script can hold. The role
// needs INSERT on the columns; a table with row-level security enabled
// takes no COPY FROM unless the role bypasses it (the server refuses).
func (d *Database) CopyFrom(ctx context.Context, target CopyTarget, rows iter.Seq2[[]any, error]) (int64, error) {
	op := fmt.Sprintf("copy into %s in database %q", target.name(), d.Name)
	if err := target.check(op); err != nil {
		return 0, err
	}
	if rows == nil {
		return 0, invalidf("pgmo: %s: rows is nil", op)
	}
	if Scripting(ctx) {
		return 0, unsupportedf("pgmo: %s: a COPY's rows are a data stream, not SQL a script can hold", op)
	}
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return 0, err
	}
	ctx, release := d.server.bound(ctx)
	defer release()
	cols, err := copyColumns(ctx, q, target, op)
	if err != nil {
		return 0, err
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name
	}
	stmt := "COPY " + target.name() + " " + quotedList(names) + " FROM STDIN"

	next, stop := iter.Pull2(rows)
	r := &copyRowReader{next: next, cols: cols, op: op}
	n, err := copyIn(ctx, q, stmt, r)
	rerr := r.close()
	stop()
	if rerr != nil {
		// The server's answer to the CopyFail r caused (57014) says less.
		return 0, rerr
	}
	if err != nil {
		return 0, fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return n, nil
}

// copyRowReader is CopyFrom's rows as COPY text, read by pgconn on its own
// goroutine: each Read converts rows until the buffer holds a chunk, and the
// first failure — the source's, a row's length, a converter's — is kept in
// err and returned, which makes pgconn abort the COPY.
//
// pgconn can return before its goroutine's last Read has (a server error or
// a broken connection mid-COPY), so Read holds mu throughout and close
// waits for it: after close, nothing calls next again, and stop may run.
type copyRowReader struct {
	mu     sync.Mutex
	closed bool
	next   func() ([]any, error, bool)
	cols   []CopyColumn
	op     string
	row    int64
	buf    []byte // converted text not yet read
	done   bool
	err    error
}

// copyChunk is how much converted text a Read gathers before it returns:
// pgconn sends each Read as one CopyData message of up to 64 KiB.
const copyChunk = 60 << 10

// close ends the reading, waiting for a Read under way, and returns the
// failure the reading kept.
func (r *copyRowReader) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.err
}

func (r *copyRowReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	for len(r.buf) < copyChunk && !r.done && r.err == nil {
		vals, err, ok := r.next()
		switch {
		case !ok:
			r.done = true
		case err != nil:
			r.err = fmt.Errorf("pgmo: %s: reading row %d: %w", r.op, r.row+1, err)
		default:
			r.row++
			r.buf, r.err = r.appendRow(r.buf, vals)
		}
	}
	if r.err != nil {
		return 0, r.err
	}
	if len(r.buf) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// appendRow appends vals as one line of COPY text to b, or the refusal of a
// row of the wrong length or a value its converter refuses.
func (r *copyRowReader) appendRow(b []byte, vals []any) ([]byte, error) {
	if len(vals) != len(r.cols) {
		return b, invalidf("pgmo: %s: row %d has %d values, want %d", r.op, r.row, len(vals), len(r.cols))
	}
	for i, v := range vals {
		if i > 0 {
			b = append(b, '\t')
		}
		text, null, err := r.cols[i].Text(v)
		if err != nil {
			if ve, ok := err.(*CopyValueError); ok {
				ve.Row = r.row
			}
			return b, fmt.Errorf("pgmo: %s: %w", r.op, err)
		}
		if null {
			b = append(b, '\\', 'N')
			continue
		}
		b = copyTextField(b, text)
	}
	return append(b, '\n'), nil
}

// CopyFromReader loads data already in a COPY format — a CSV file, a
// previous CopyTo's output — from r into target with COPY … FROM STDIN,
// and returns the number of rows stored. The data's columns are
// target.Columns in order, or with none every column but the generated
// ones; opts says how it is written. r is streamed to the server as it is
// and the server parses it: a line it refuses fails the load with its
// *pgconn.PgError, whose Where names the line and column.
//
// As CopyFrom, the load is one statement in a transaction of its own —
// any failure, r's included (returned wrapped), stores nothing — r is read
// on another goroutine, and under WithScript it is refused with
// ErrUnsupported. Options that do not fit a load or the format are refused
// with ErrInvalidRequest before anything is sent.
func (d *Database) CopyFromReader(ctx context.Context, target CopyTarget, r io.Reader, opts CopyOptions) (int64, error) {
	op := fmt.Sprintf("copy into %s in database %q", target.name(), d.Name)
	if err := target.check(op); err != nil {
		return 0, err
	}
	if r == nil {
		return 0, invalidf("pgmo: %s: the reader is nil", op)
	}
	with, err := opts.clause(copyLoad, op)
	if err != nil {
		return 0, err
	}
	if Scripting(ctx) {
		return 0, unsupportedf("pgmo: %s: a COPY's data is a stream, not SQL a script can hold", op)
	}
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return 0, err
	}
	ctx, release := d.server.bound(ctx)
	defer release()
	stmt := "COPY " + target.name()
	if len(target.Columns) > 0 {
		stmt += " " + quotedList(target.Columns)
	}
	stmt += " FROM STDIN" + with

	src := &readErrKeeper{r: r}
	n, err := copyIn(ctx, q, stmt, src)
	if rerr := src.close(); rerr != nil {
		return 0, fmt.Errorf("pgmo: %s: reading the data: %w", op, rerr)
	}
	if err != nil {
		return 0, fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return n, nil
}

// readErrKeeper is r keeping its first error other than io.EOF, which
// CopyFromReader returns in place of the server's answer to the CopyFail.
// As copyRowReader, a Read holds mu and close waits for it, so r is not
// read after CopyFromReader returns.
type readErrKeeper struct {
	mu     sync.Mutex
	closed bool
	r      io.Reader
	err    error
}

// close ends the reading, waiting for a Read under way, and returns the
// error r returned.
func (k *readErrKeeper) close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	return k.err
}

func (k *readErrKeeper) Read(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := k.r.Read(p)
	if err != nil && err != io.EOF && k.err == nil {
		k.err = err
	}
	return n, err
}

// CopyTo exports target with COPY (SELECT … FROM target) TO STDOUT, writing
// the data to w in opts' format as the server sends it, and returns the
// number of rows written. target.Columns are the columns written, in order;
// none writes every column. The SELECT form takes any relation the role may
// read — a view, a materialized view, a foreign or partitioned table — and,
// as a SELECT does, a parent table's rows include its inheritance
// children's.
//
// A failure part-way leaves what w already took; w's own error ends the
// export, and the session with it. It is never retried, for the same
// reason. Options that do not fit an export or the format are refused with
// ErrInvalidRequest before anything is sent.
func (d *Database) CopyTo(ctx context.Context, w io.Writer, target CopyTarget, opts CopyOptions) (int64, error) {
	op := fmt.Sprintf("copy from %s in database %q", target.name(), d.Name)
	if err := target.check(op); err != nil {
		return 0, err
	}
	cols := "*"
	if len(target.Columns) > 0 {
		cols = strings.Trim(quotedList(target.Columns), "()")
	}
	return d.export(ctx, w, "SELECT "+cols+" FROM "+target.name(), opts, op)
}

// CopyQueryTo exports query's result with COPY (query) TO STDOUT, writing
// the data to w in opts' format, and returns the number of rows written.
// query is one statement COPY takes — a SELECT, VALUES, or an INSERT,
// UPDATE, DELETE or MERGE with RETURNING — sent as written; a text holding
// a second statement, or a $N parameter (COPY binds none), is refused with
// ErrInvalidRequest before anything is sent.
//
// The query runs in a transaction of its own that commits, so what a
// writing query did stays done; under WithScript it is refused with
// ErrInvalidRequest, as running it is not something a script can capture.
// Otherwise as CopyTo.
func (d *Database) CopyQueryTo(ctx context.Context, w io.Writer, query string, opts CopyOptions) (int64, error) {
	op := fmt.Sprintf("copy from a query in database %q", d.Name)
	params, err := oneStatement(query, op, "COPY")
	if err != nil {
		return 0, err
	}
	if params {
		return 0, invalidf("pgmo: %s: the query holds a $N parameter, which COPY cannot bind", op)
	}
	if Scripting(ctx) {
		return 0, invalidf("pgmo: %s: the query runs, which a script cannot capture; export outside WithScript", op)
	}
	return d.export(ctx, w, firstStatement(query), opts, op)
}

// firstStatement is sql up to its first top-level semicolon: the one
// statement oneStatement found, without the terminator and what may follow
// it, which inside COPY's parentheses would be a syntax error.
func firstStatement(sql string) string {
	for sp := range pgsql.Spans(sql) {
		if sp.Kind != pgsql.SpanCode {
			continue
		}
		if i := strings.IndexByte(sql[sp.Start:sp.End], ';'); i >= 0 {
			return sql[:sp.Start+i]
		}
	}
	return sql
}

// export is CopyTo's and CopyQueryTo's export of query.
func (d *Database) export(ctx context.Context, w io.Writer, query string, opts CopyOptions, op string) (int64, error) {
	if w == nil {
		return 0, invalidf("pgmo: %s: the writer is nil", op)
	}
	with, err := opts.clause(copyExport, op)
	if err != nil {
		return 0, err
	}
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return 0, err
	}
	ctx, release := d.server.bound(ctx)
	defer release()
	// A newline before the closing parenthesis ends a trailing -- comment.
	n, err := copyOut(ctx, q, "COPY ("+query+"\n) TO STDOUT"+with, w)
	if err != nil {
		return 0, fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return n, nil
}
