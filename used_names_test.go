package pgmo_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// UsedNames reads in its own database, fills every field from its own
// column, and reads both namespaces outside the system schemas.
func TestUsedNames(t *testing.T) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("FROM pg_catalog.pg_type t", rowsOf([]uint32{pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID},
		[]any{"app", "orders", false}, []any{"app", "orders", true}, []any{"Sales", "mood", true}))
	readsOnlyIn(t, f, "FROM pg_catalog.pg_type t")
	got, err := f.Server().DatabaseRef("appdb").UsedNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []pgmo.UsedName{{Schema: "app", Name: "orders"}, {Schema: "app", Name: "orders", Type: true}, {Schema: "Sales", Name: "mood", Type: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("UsedNames = %+v, want %+v", got, want)
	}
	q := other.Queries()[len(other.Queries())-1].Text
	for _, w := range []string{
		"FROM pg_catalog.pg_class c\nJOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace\nWHERE NOT (pg_catalog.starts_with(n.nspname, 'pg_') OR n.nspname = 'information_schema')",
		"FROM pg_catalog.pg_type t\nJOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace\nWHERE NOT (pg_catalog.starts_with(n.nspname, 'pg_') OR n.nspname = 'information_schema')",
		"ORDER BY 1, 2, 3",
	} {
		if !strings.Contains(q, w) {
			t.Errorf("no %q in\n%s", w, q)
		}
	}

	f = pgmotest.New(t)
	f.Database("appdb").On("pg_type", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied"}))
	_, err = f.Server().DatabaseRef("appdb").UsedNames(t.Context())
	if !pgmo.IsPermissionDenied(err) || !strings.HasPrefix(err.Error(), `pgmo: read used names of database "appdb": `) {
		t.Errorf("refused: err = %v, want the server's 42501 wrapped once naming the read", err)
	}
}
