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

// Catalog reads in its own database, zips each row's column arrays, and
// leaves out the TOAST and temporary schemas in every read.
func TestCatalog(t *testing.T) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("current_schemas", rowsOf([]uint32{pgtype.TextArrayOID}, []any{[]string{"pg_catalog", "public"}}))
	other.On("FROM pg_catalog.pg_namespace n\nWHERE", rowsOf([]uint32{pgtype.TextOID}, []any{"app"}, []any{"public"}))
	other.On("FROM pg_catalog.pg_class c", rowsOf(
		[]uint32{pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.BoolArrayOID},
		[]any{"app", "orders", "table", []string{"id", "note"}, []string{"integer", "text"}, []bool{true, false}},
		[]any{"app", "v", "view", []string{}, []string{}, []bool{}}))
	other.On("FROM pg_catalog.pg_proc p", rowsOf(
		[]uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TextArrayOID, pgtype.TextArrayOID},
		[]any{uint32(42), "app", "f", "function", "SETOF record", true, []string{"a"}, []string{"integer"}}))
	other.On("FROM pg_catalog.pg_type t", rowsOf([]uint32{pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID},
		[]any{"app", "mood", false}, []any{"app", "pos", true}))
	readsOnlyIn(t, f, "FROM pg_catalog.pg_type t")
	got, err := f.Server().DatabaseRef("appdb").Catalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := &pgmo.Catalog{
		SearchPath: []string{"pg_catalog", "public"},
		Schemas:    []string{"app", "public"},
		Relations: []pgmo.CatalogRelation{
			{Schema: "app", Name: "orders", Kind: "table", Columns: []pgmo.CatalogColumn{{Name: "id", Type: "integer", NotNull: true}, {Name: "note", Type: "text"}}},
			{Schema: "app", Name: "v", Kind: "view"},
		},
		Routines: []pgmo.CatalogRoutine{{OID: 42, Schema: "app", Name: "f", Kind: "function", Returns: "SETOF record", ReturnsSet: true,
			Columns: []pgmo.CatalogColumn{{Name: "a", Type: "integer"}}}},
		Types: []pgmo.CatalogType{{Schema: "app", Name: "mood"}, {Schema: "app", Name: "pos", Domain: true}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Catalog = %+v\nwant %+v", got, want)
	}
	for _, q := range other.Queries() {
		if strings.Contains(q.Text, "current_schemas") {
			continue
		}
		if !strings.Contains(q.Text, `!~ '^pg_(toast|temp_|toast_temp_)'`) {
			t.Errorf("no TOAST/temp schema exclusion in\n%s", q.Text)
		}
	}

	f = pgmotest.New(t)
	f.Database("appdb").On("current_schemas", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied"}))
	_, err = f.Server().DatabaseRef("appdb").Catalog(t.Context())
	if !pgmo.IsPermissionDenied(err) || !strings.HasPrefix(err.Error(), `pgmo: read the catalog of database "appdb": `) {
		t.Errorf("refused: err = %v, want the server's 42501 wrapped once naming the read", err)
	}
}
