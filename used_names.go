package pgmo

import (
	"context"
	"fmt"
)

// used_names.go is the names taken in a database's user schemas, the two
// namespaces a CREATE in a schema is refused for reusing ("relation … already
// exists", "type … already exists"), in one cheap read: what a create dialog
// checks a typed name against without reading every family whole.

// UsedName is one name taken in a schema.
type UsedName struct {
	Schema, Name string

	// Type reports a pg_type name — any type: a relation's row type, an
	// array type (_name), a domain, an enum — and false a pg_class one: a
	// table, view, materialized view, sequence, index, foreign table or a
	// composite type's relation. A relation with a row type (all but an
	// index) takes its name in both. Checked on pg15 and pg18: CREATE
	// TABLE, VIEW and MATERIALIZED VIEW are refused a name taken in either
	// (42P07 a relation's, 42710 a type's); CREATE INDEX only a relation's,
	// CREATE TYPE and DOMAIN only a type's — an index and a type may share
	// a name.
	Type bool
}

// usedNamesSelect reads pg_class and pg_type names outside the system
// schemas, where no role creates anything.
var usedNamesSelect = `SELECT n.nspname::pg_catalog.text, c.relname::pg_catalog.text, false
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE NOT ` + systemSchema("n.nspname") + `
UNION ALL
SELECT n.nspname::pg_catalog.text, t.typname::pg_catalog.text, true
FROM pg_catalog.pg_type t
JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
WHERE NOT ` + systemSchema("n.nspname") + `
ORDER BY 1, 2, 3`

// UsedNames lists the relation and type names taken in the database's
// non-system schemas, ordered by schema, name, and relations before types.
// It reads through the database's own pool, and sees every name whatever
// the role's privileges (the catalogs are readable by all).
func (d *Database) UsedNames(ctx context.Context) ([]UsedName, error) {
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return nil, err
	}
	return scanRows(ctx, q, fmt.Sprintf("read used names of database %q", d.Name), func(scan func(...any) error) (UsedName, error) {
		var u UsedName
		err := scan(&u.Schema, &u.Name, &u.Type)
		return u, err
	}, usedNamesSelect)
}
