package pgmo

import "context"

// ============================================================
// Statistics object writes
// ============================================================
//
// statistics_write.go is a statistics object's DROP STATISTICS (CASCADE
// opt-in) and ALTER STATISTICS … RENAME TO / SET SCHEMA. Each needs the
// object's ownership, left to the server (42501).

func (s *StatisticsObject) ddl(verb string) (ddlObject, error) {
	return s.db.qualified(verb, "STATISTICS", s.Schema, s.Name)
}

// Drop drops the statistics object (DROP STATISTICS), with CASCADE when
// opts.Cascade. The table's own statistics are not touched.
func (s *StatisticsObject) Drop(ctx context.Context, opts DropOptions) error {
	return dropObject(ctx, s.ddl, opts)
}

// Rename renames the statistics object (ALTER STATISTICS … RENAME TO),
// mirrored onto Name (not under WithScript).
func (s *StatisticsObject) Rename(ctx context.Context, newName string) error {
	return renameObject(ctx, s.ddl, newName, &s.Name)
}

// SetSchema moves the statistics object to schema (ALTER STATISTICS … SET
// SCHEMA), mirrored onto Schema (not under WithScript). Its table stays
// where it is.
func (s *StatisticsObject) SetSchema(ctx context.Context, schema string) error {
	return moveObject(ctx, s.ddl, schema, &s.Schema)
}
