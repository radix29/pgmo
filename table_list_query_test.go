package pgmo

import (
	"strings"
	"testing"
)

// The Tables, Views and Materialized Views listings read an object's extension,
// comment and parents through joins: a subquery per row takes the server's
// estimate past jit_above_cost from some 3,000 tables, and it then spends
// seconds compiling the statement.
func TestRelationListingsHaveNoCatalogSubqueryPerRow(t *testing.T) {
	for name, sql := range map[string]string{
		"tables": tableListSelect, "views": viewSelect, "materialized views": materializedViewSelect,
	} {
		list, _, _ := strings.Cut(sql, "\nFROM pg_catalog.pg_class c")
		for _, bad := range []string{"obj_description", "pg_catalog.pg_depend", "pg_catalog.pg_inherits"} {
			if strings.Contains(list, bad) {
				t.Errorf("%s: %s in the select list, read once per row", name, bad)
			}
		}
	}
	if !strings.Contains(tableSelect, tableParents) {
		t.Error("the by-name read goes over the whole of pg_inherits")
	}
}
