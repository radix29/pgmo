//go:build livedb

package pgmo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo/pgsql"
)

// TestLiveCopy runs P6.7's COPY in a throwaway database: rows from Go into
// every kind of column — an enum, a domain over one, an array, jsonb, bytea,
// timestamps, a generated column left out — read back exact; the export of
// the table and a query in text, CSV and binary, and the binary export
// loaded back; a CSV file with a header; and the failures, each storing
// nothing — a value the converter refuses (row and column named), one the
// server refuses (its Where naming the line), a source error, a short row —
// and a load undone by the InTransaction it ran in.
func TestLiveCopy(t *testing.T) {
	admin, ctx, done := liveDBTimeout(t, 2*time.Minute)
	t.Cleanup(done)
	q := pgsql.QuoteIdent
	db := fmt.Sprintf(`pgmo_live_copy_%d "DB"`, time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+q(db)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+q(db)+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database: %v", err)
		}
	})
	conn := liveScratchConn(t, ctx, db)
	for _, stmt := range []string{
		`CREATE SCHEMA "C s"`,
		`CREATE TYPE "C s".mood AS ENUM ('sad', 'ok', 'happy')`,
		`CREATE DOMAIN "C s".good_mood AS "C s".mood CHECK (VALUE <> 'sad')`,
		`CREATE DOMAIN "C s".small AS integer CHECK (VALUE < 100)`,
		`CREATE TABLE "C s"."T" (
		   id integer PRIMARY KEY,
		   "Name" varchar(10),
		   mood "C s".good_mood,
		   n "C s".small,
		   tags text[],
		   doc jsonb,
		   raw bytea,
		   at timestamptz,
		   day date,
		   amount numeric(10, 2),
		   twice integer GENERATED ALWAYS AS (id * 2) STORED)`,
		`CREATE TABLE "C s".copy2 (LIKE "C s"."T")`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	s, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, Database: "postgres", ApplicationName: "pgmo - live copy"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	d := s.DatabaseRef(db)
	tgt := CopyTarget{Schema: "C s", Table: "T"}
	count := func(table string) (n int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT pg_catalog.count(*) FROM "C s".`+q(table)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The columns a load writes: every one but the generated, the domains
	// unwrapped to their base.
	cols, err := d.CopyColumns(ctx, tgt)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cols {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "id,Name,mood,n,tags,doc,raw,at,day,amount" {
		t.Errorf("columns %s", got)
	}
	if cols[3].Type != `"C s".small` || cols[3].BaseTypeOID != 23 || !cols[0].NotNull {
		t.Errorf("columns %+v", cols)
	}
	if _, err := d.CopyColumns(ctx, CopyTarget{Schema: "C s", Table: "t"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a table in another case: %v, want ErrNotFound", err)
	}

	// Rows from Go, read back as the server stores them.
	at := time.Date(2026, 12, 2, 10, 11, 12, 345678000, time.UTC)
	rows := [][]any{
		{1, "tab\there", "happy", 7, []string{"a", "b c"}, map[string]any{"k": []int{1}}, []byte{0, 0xff}, at, at, 12.5},
		{2, `back\slash`, nil, nil, nil, `{"raw": null}`, nil, nil, nil, "3.14159"},
		{int64(3), "new\nline", "ok", int16(99), []string{}, nil, []byte{}, at.Add(time.Hour), at, 0},
	}
	n, err := d.CopyFrom(ctx, tgt, SliceRows(rows))
	if err != nil || n != 3 {
		t.Fatalf("CopyFrom: %d, %v", n, err)
	}
	var dump string
	if err := conn.QueryRow(ctx, `SELECT pg_catalog.string_agg(pg_catalog.format('%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s',
		id, "Name", mood, n, tags, doc, raw, at AT TIME ZONE 'UTC', day, amount, twice), E'\n' ORDER BY id) FROM "C s"."T"`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	want := "1|tab\there|happy|7|{a,\"b c\"}|{\"k\": [1]}|\\x00ff|2026-12-02 10:11:12.345678|2026-12-02|12.50|2\n" +
		"2|back\\slash||||{\"raw\": null}||||3.14|4\n" +
		"3|new\nline|ok|99|{}||\\x|2026-12-02 11:11:12.345678|2026-12-02|0.00|6"
	if dump != want {
		t.Errorf("stored:\n%s\nwant:\n%s", dump, want)
	}

	// Failures store nothing.
	before := count("T")
	failed := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no error", what)
		}
		if n := count("T"); n != before {
			t.Errorf("%s: %d rows, want %d", what, n, before)
		}
	}
	_, err = d.CopyFrom(ctx, tgt, SliceRows([][]any{{10, "a", nil, nil, nil, nil, nil, nil, nil, nil}, {11, "a", nil, 2.5, nil, nil, nil, nil, nil, nil}}))
	var ve *CopyValueError
	if !errors.As(err, &ve) || ve.Row != 2 || ve.Column != "n" {
		t.Errorf("a fraction for an integer domain: %v", err)
	}
	failed("converter refusal", err)
	_, err = d.CopyFrom(ctx, tgt, SliceRows([][]any{{10, "a", nil, nil, nil, nil, nil, nil, nil, nil}, {11, "a", "sad", nil, nil, nil, nil, nil, nil, nil}}))
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" || !strings.Contains(pe.Where, "line 2") {
		t.Errorf("a value the domain refuses: %v (where %q)", err, func() string {
			if pe != nil {
				return pe.Where
			}
			return ""
		}())
	}
	failed("server refusal", err)
	boom := errors.New("boom")
	_, err = d.CopyFrom(ctx, tgt, func(yield func([]any, error) bool) {
		if yield([]any{10, "a", nil, nil, nil, nil, nil, nil, nil, nil}, nil) {
			yield(nil, boom)
		}
	})
	if !errors.Is(err, boom) {
		t.Errorf("a source error: %v", err)
	}
	failed("source error", err)
	_, err = d.CopyFrom(ctx, tgt, SliceRows([][]any{{10}}))
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("a short row: %v", err)
	}
	failed("short row", err)
	// InTransaction's session is bound to its Server's database.
	sd, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, Database: db, ApplicationName: "pgmo - live copy"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sd.Close)
	err = sd.InTransaction(ctx, func(ctx context.Context) error {
		if _, err := sd.DatabaseRef(db).CopyFrom(ctx, CopyTarget{Schema: "C s", Table: "T", Columns: []string{"id"}}, SliceRows([][]any{{20}, {21}})); err != nil {
			return err
		}
		return errors.New("undo")
	})
	if err == nil || err.Error() != "undo" {
		t.Errorf("InTransaction: %v", err)
	}
	failed("rolled back", errors.New("expected"))

	// Export: the table in each format, a query, and the binary form loaded
	// back into a copy.
	var buf bytes.Buffer
	n, err = d.CopyTo(ctx, &buf, CopyTarget{Schema: "C s", Table: "T", Columns: []string{"id", "Name", "twice"}}, CopyOptions{Format: CopyCSV, Header: true})
	if want := "id,Name,twice\n1,tab\there,2\n2,back\\slash,4\n3,\"new\nline\",6\n"; err != nil || n != 3 || buf.String() != want {
		t.Errorf("CSV export: %d, %v\n%q\nwant %q", n, err, buf.String(), want)
	}
	buf.Reset()
	null := "-"
	n, err = d.CopyQueryTo(ctx, &buf, `SELECT id, mood FROM "C s"."T" WHERE id > 1 ORDER BY id; -- the end`, CopyOptions{Delimiter: "|", Null: &null})
	if want := "2|-\n3|ok\n"; err != nil || n != 2 || buf.String() != want {
		t.Errorf("query export: %d, %v %q", n, err, buf.String())
	}
	buf.Reset()
	if n, err = d.CopyTo(ctx, &buf, tgt, CopyOptions{Format: CopyBinary}); err != nil || n != 3 {
		t.Fatalf("binary export: %d, %v", n, err)
	}
	// LIKE copies no generated expression: copy2's twice is plain.
	n, err = d.CopyFromReader(ctx, CopyTarget{Schema: "C s", Table: "copy2"}, &buf, CopyOptions{Format: CopyBinary})
	if err != nil || n != 3 {
		t.Errorf("binary load: %d, %v", n, err)
	}
	var same bool
	if err := conn.QueryRow(ctx, `SELECT (SELECT pg_catalog.array_agg(t ORDER BY id)::text FROM "C s"."T" t)
		= (SELECT pg_catalog.array_agg(t ORDER BY id)::text FROM "C s".copy2 t)`).Scan(&same); err != nil || !same {
		t.Errorf("binary round trip: same %t, %v", same, err)
	}

	// A CSV file with a header, a column list, and a quoted empty string.
	csv := "id,Name,mood\n30,\"\",ok\n31,,\n"
	n, err = d.CopyFromReader(ctx, CopyTarget{Schema: "C s", Table: "T", Columns: []string{"id", "Name", "mood"}},
		strings.NewReader(csv), CopyOptions{Format: CopyCSV, Header: true})
	if err != nil || n != 2 {
		t.Fatalf("CSV load: %d, %v", n, err)
	}
	var emptyName, nullName bool
	if err := conn.QueryRow(ctx, `SELECT (SELECT "Name" = '' FROM "C s"."T" WHERE id = 30), (SELECT "Name" IS NULL FROM "C s"."T" WHERE id = 31)`).Scan(&emptyName, &nullName); err != nil || !emptyName || !nullName {
		t.Errorf("CSV empties: %t %t %v", emptyName, nullName, err)
	}
	before = count("T")
	_, err = d.CopyFromReader(ctx, tgt, io.MultiReader(strings.NewReader("40\tx\n"), errReader{boom}), CopyOptions{})
	if !errors.Is(err, boom) {
		t.Errorf("a reader error: %v", err)
	}
	failed("reader error", err)
}

// errReader fails every Read with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
