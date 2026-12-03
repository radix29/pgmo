package pgmo_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// space_test.go covers the whole-database size reads a Details pane shows:
// Database.TableSizes, Database.SpaceByKind and Database.TupleCounts.

// readsOnlyIn fails the test on a read of table in the connected database:
// each of these reads belongs in its own database's pool.
func readsOnlyIn(t *testing.T, f *pgmotest.Fake, table string) {
	f.On(table, func(q pgmotest.Query) pgmotest.Result {
		t.Errorf("read in the connected database: %q", q.Text)
		return pgmotest.Result{}
	})
}

// TableSizes reads in its own database, pushes its filter into the query
// and fills every field from its own column.
func TestTableSizesFillEveryField(t *testing.T) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("pg_total_relation_size", rowsOf(types(one(pgtype.OIDOID), txt(2), i8(3)),
		[]any{uint32(16400), "app", "t", int64(1), int64(2), int64(3)}))
	readsOnlyIn(t, f, "pg_total_relation_size")
	got, err := f.Server().DatabaseRef("appdb").TableSizes(t.Context(),
		pgmo.ObjectFilter{Schema: []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: "app"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := pgmo.TableSizeRow{OID: 16400, Schema: "app", Name: "t", TableSize: pgmo.TableSize{Data: 1, Indexes: 2, Total: 3}}
	if len(got) != 1 || *got[0] != want {
		t.Fatalf("TableSizes = %+v, want [%+v]", got, want)
	}
	q := other.Queries()[len(other.Queries())-1]
	if !strings.Contains(q.Text, "n.nspname = $1") || q.Arg(0) != "app" || !strings.Contains(q.Text, "c.relkind IN ('r', 'p')") {
		t.Errorf("filter not pushed or kinds wrong: %q %v", q.Text, q.Args)
	}
}

// SpaceByKind reads in its own database, fills every field in order, and
// leaves the shared catalogs out; Other is the rest, never negative.
func TestSpaceByKind(t *testing.T) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("pg_database_size", rowsOf(i8(4), []any{int64(100), int64(40), int64(30), int64(20)}))
	readsOnlyIn(t, f, "pg_database_size")
	got, err := f.Server().DatabaseRef("appdb").SpaceByKind(t.Context())
	if want := (pgmo.DatabaseSpace{Total: 100, Tables: 40, Indexes: 30, TOAST: 20}); err != nil || got != want {
		t.Fatalf("SpaceByKind = %+v, %v; want %+v", got, err, want)
	}
	if got.Other() != 10 {
		t.Errorf("Other = %d, want 10", got.Other())
	}
	if q := other.Queries()[len(other.Queries())-1]; !strings.Contains(q.Text, "NOT c.relisshared") {
		t.Errorf("shared catalogs counted:\n%s", q.Text)
	}
	if o := (pgmo.DatabaseSpace{Total: 10, Tables: 8, Indexes: 4}).Other(); o != 0 {
		t.Errorf("parts past Total: Other = %d, want 0", o)
	}

	f = pgmotest.New(t)
	f.Database("appdb").On("pg_database_size", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied for database appdb"}))
	_, err = f.Server().DatabaseRef("appdb").SpaceByKind(t.Context())
	if !pgmo.IsPermissionDenied(err) || !strings.HasPrefix(err.Error(), `pgmo: read space of database "appdb": `) {
		t.Errorf("refused: err = %v, want the server's 42501 wrapped once naming the read", err)
	}
}

// TupleCounts reads in its own database, fills both fields and leaves the
// TOAST tables out.
func TestTupleCounts(t *testing.T) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("pg_stat_all_tables", rowsOf(i8(2), []any{int64(7), int64(3)}))
	readsOnlyIn(t, f, "pg_stat_all_tables")
	got, err := f.Server().DatabaseRef("appdb").TupleCounts(t.Context())
	if want := (pgmo.TupleCounts{Live: 7, Dead: 3}); err != nil || got != want {
		t.Fatalf("TupleCounts = %+v, %v; want %+v", got, err, want)
	}
	if q := other.Queries()[len(other.Queries())-1]; !strings.Contains(q.Text, "c.relkind <> 't'") {
		t.Errorf("TOAST tables counted:\n%s", q.Text)
	}
}
