package pgmo

import (
	"context"

	"github.com/radix29/pgmo/pgsql"
)

// ============================================================
// Rule writes
// ============================================================
//
// rule_write.go is a rewrite rule's DROP RULE … ON (CASCADE opt-in) and
// ALTER RULE … ON … RENAME TO. Each needs the relation's ownership, left to
// the server (42501). A view's _RETURN rule is its query: the server
// refuses to drop or rename it.

func (r *Rule) ddl(verb string) (ddlObject, error) {
	if r.Name == "" {
		return ddlObject{}, invalidf("pgmo: %s rule: no name", verb)
	}
	if err := requireQualified(verb+" rule "+pgsql.QuoteIdent(r.Name)+" on relation", r.Schema, r.Table); err != nil {
		return ddlObject{}, err
	}
	return ddlObject{keyword: "RULE", name: pgsql.QuoteIdent(r.Name) + " ON " + r.QualifiedTable(), run: r.db.exec}, nil
}

// Drop drops the rule (DROP RULE … ON), with CASCADE when opts.Cascade.
func (r *Rule) Drop(ctx context.Context, opts DropOptions) error {
	return dropObject(ctx, r.ddl, opts)
}

// Rename renames the rule (ALTER RULE … ON … RENAME TO), mirrored onto Name
// (not under WithScript).
func (r *Rule) Rename(ctx context.Context, newName string) error {
	return renameObject(ctx, r.ddl, newName, &r.Name)
}
