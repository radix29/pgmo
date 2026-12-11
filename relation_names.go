package pgmo

// relation_names.go names relations by OID in one database: what a
// cluster-wide read (Server.Locks, Server.Progress) leaves unnamed for a
// relation of a database other than the one it ran in, since only that
// database's catalog has the name.

import (
	"context"
	"fmt"
)

// relationNamesQuery is RelationNames' read: the pg_class rows of $1.
const relationNamesQuery = `SELECT c.oid, n.nspname::pg_catalog.text, c.relname::pg_catalog.text
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = ANY($1::pg_catalog.oid[])`

// RelationNames returns the schema and name of each of oids that is a
// relation of this database (a table, index, sequence, view, …) or a shared
// catalog, which every database lists. An OID with no such relation — one
// of another database, or dropped since it was read — is absent from the
// map. No OIDs read nothing.
func (d *Database) RelationNames(ctx context.Context, oids []OID) (map[OID]ObjectName, error) {
	if len(oids) == 0 {
		return map[OID]ObjectName{}, nil
	}
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return nil, err
	}
	arg := make([]uint32, len(oids))
	for i, o := range oids {
		arg[i] = uint32(o)
	}
	type named struct {
		oid  OID
		name ObjectName
	}
	rows, err := scanRows(ctx, q, fmt.Sprintf("name relations in database %q", d.Name),
		func(scan func(...any) error) (named, error) {
			var n named
			err := scan(&n.oid, &n.name.Schema, &n.name.Name)
			return n, err
		}, relationNamesQuery, arg)
	if err != nil {
		return nil, err
	}
	out := make(map[OID]ObjectName, len(rows))
	for _, n := range rows {
		out[n.oid] = n.name
	}
	return out, nil
}
