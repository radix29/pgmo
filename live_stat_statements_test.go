//go:build livedb

package pgmo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/radix29/pgmo/pgsql"
)

// TestLiveStatStatements runs a statement of its own three times and finds
// it in pg_stat_statements under each order and filter; checks a plain role
// sees it with its text and query id hidden and may not reset; then resets
// that statement alone — never the lab's other statements. Needs the
// extension installed in the -livedb database and preloaded, as on the lab
// clusters. P6.3.
func TestLiveStatStatements(t *testing.T) {
	admin, ctx, done := liveDB(t)
	t.Cleanup(done)
	schema := fmt.Sprintf("pgmo_live_pss_%d", time.Now().UnixNano())
	qs := pgsql.QuoteIdent(schema)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+qs+"; CREATE TABLE "+qs+".t (a integer); INSERT INTO "+qs+".t VALUES (1), (2)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+qs+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})

	s, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, ApplicationName: "pgmo - live pg_stat_statements"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	db := s.DatabaseRef(s.CurrentDatabase())

	p, err := db.StatStatements(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Available(); err != nil {
		t.Skipf("pg_stat_statements is not usable here: %v", err)
	}
	var version string
	if err := admin.QueryRow(ctx, "SELECT extversion FROM pg_catalog.pg_extension WHERE extname = 'pg_stat_statements'").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if !p.Installed || !p.Preloaded || p.Version != version || p.Schema == "" || p.Max <= 0 || p.Track == "" ||
		p.ComputeQueryID == "" || p.StatsReset.IsZero() || p.Database() != db || p.DatabaseOID == 0 || !p.CanReset {
		t.Errorf("setup = %+v", *p)
	}

	// The workload: one normalized statement, three calls of two rows, on a
	// connection of its own.
	c, err := pgx.Connect(ctx, *liveConnString)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	for i := range 3 {
		if _, err := c.Exec(ctx, "SELECT a + $1 FROM "+qs+".t", i); err != nil {
			t.Fatal(err)
		}
	}
	var roleOID, dbOID OID
	if err := c.QueryRow(ctx, "SELECT r.oid, d.oid FROM pg_catalog.pg_roles r, pg_catalog.pg_database d WHERE r.rolname = current_user AND d.datname = current_database()").Scan(&roleOID, &dbOID); err != nil {
		t.Fatal(err)
	}

	all, err := p.Top(ctx, TopStatementsOptions{OrderBy: StatementsByCalls, DatabaseOID: dbOID, RoleOID: roleOID})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(x *StatementStats) bool { return strings.Contains(x.Query, schema+".t") })
	if i < 0 {
		t.Fatalf("the workload is not among %d statements", len(all))
	}
	w := all[i]
	if w.Calls != 3 || w.Rows != 6 || w.QueryID == 0 || w.RoleOID != roleOID || w.Role == "" || w.DatabaseOID != dbOID ||
		w.Database != s.CurrentDatabase() || !w.TopLevel || w.DetailsHidden || w.TotalExecTime <= 0 ||
		w.SharedBlocksHit+w.SharedBlocksRead == 0 || w.SampledAt.IsZero() || !strings.Contains(w.Query, "$1") {
		t.Errorf("workload = %+v", *w)
	}
	if p.DatabaseOID != dbOID {
		t.Errorf("DatabaseOID = %d, want %d", p.DatabaseOID, dbOID)
	}
	if extensionAtLeast(version, "1.11") == w.StatsSince.IsZero() {
		t.Errorf("version %s: StatsSince %v", version, w.StatsSince)
	}
	for j := 1; j < len(all); j++ {
		if all[j].Calls > all[j-1].Calls {
			t.Fatalf("by calls: %d after %d", all[j].Calls, all[j-1].Calls)
		}
	}

	// Every order runs; the query-id filter finds the workload alone, and
	// OmitText leaves its text out.
	for order := range statementOrderBy {
		top, err := p.Top(ctx, TopStatementsOptions{OrderBy: order, Limit: 5, TopLevelOnly: true})
		if err != nil {
			t.Errorf("order %d: %v", order, err)
		} else if len(top) == 0 || len(top) > 5 {
			t.Errorf("order %d: %d statements", order, len(top))
		}
	}
	one, err := p.Top(ctx, TopStatementsOptions{QueryID: w.QueryID, RoleOID: roleOID, OmitText: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].QueryID != w.QueryID || one[0].Calls != 3 || one[0].Query != "" {
		t.Errorf("by query id, no text: %+v", one)
	}

	// A plain role sees the counters, not the text or the query id, and may
	// not reset.
	weak := schema + "_weak"
	if _, err := admin.Exec(ctx, "CREATE ROLE "+pgsql.QuoteIdent(weak)+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP ROLE "+pgsql.QuoteIdent(weak)); err != nil {
			t.Errorf("drop role: %v", err)
		}
	})
	err = s.InTransaction(ctx, func(ctx context.Context) error {
		if _, err := s.on(ctx).Exec(ctx, "SET LOCAL ROLE "+pgsql.QuoteIdent(weak)); err != nil {
			return err
		}
		seen, err := p.Top(ctx, TopStatementsOptions{DatabaseOID: dbOID, RoleOID: roleOID, OrderBy: StatementsByCalls})
		if err != nil {
			return err
		}
		if len(seen) == 0 {
			t.Errorf("as %s: no statements", weak)
		}
		if i := slices.IndexFunc(seen, func(x *StatementStats) bool {
			return !x.DetailsHidden || x.QueryID != 0 || x.Query != "" || x.Calls == 0
		}); i >= 0 {
			t.Errorf("as %s: statement %d of %d not hidden: %+v", weak, i, len(seen), *seen[i])
		}
		if weakView, err := db.StatStatements(ctx); err != nil {
			return err
		} else if weakView.CanReset || weakView.DatabaseOID != dbOID {
			t.Errorf("as %s: CanReset %v, DatabaseOID %d", weak, weakView.CanReset, weakView.DatabaseOID)
		}
		if err := p.Reset(ctx, StatementReset{QueryID: w.QueryID}); !IsPermissionDenied(err) {
			t.Errorf("Reset as %s: %v, want a permission error", weak, err)
		}
		return errors.New("roll back")
	})
	if err == nil || err.Error() != "roll back" {
		t.Fatalf("InTransaction as %s: %v", weak, err)
	}

	// MinMaxOnly (1.11) keeps the counts; a reset by query id removes the
	// entry. Both touch the workload alone.
	mm := StatementReset{RoleOID: roleOID, DatabaseOID: dbOID, QueryID: w.QueryID, MinMaxOnly: true}
	if err := p.Reset(ctx, mm); !extensionAtLeast(version, "1.11") {
		if !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("MinMaxOnly on %s: %v, want ErrUnsupportedVersion", version, err)
		}
	} else if err != nil {
		t.Fatal(err)
	} else if after, err := p.Top(ctx, TopStatementsOptions{QueryID: w.QueryID, RoleOID: roleOID}); err != nil {
		t.Fatal(err)
	} else if len(after) != 1 || after[0].Calls != 3 || !after[0].MinMaxStatsSince.After(w.MinMaxStatsSince) || after[0].MaxExecTime != 0 {
		t.Errorf("after a min/max reset: %+v", after)
	}
	if err := db.StatStatementsRef(p.Schema).Reset(ctx, StatementReset{RoleOID: roleOID, DatabaseOID: dbOID, QueryID: w.QueryID}); err != nil {
		t.Fatal(err)
	}
	if gone, err := p.Top(ctx, TopStatementsOptions{QueryID: w.QueryID, RoleOID: roleOID}); err != nil || len(gone) != 0 {
		t.Errorf("after the reset: %+v, %v", gone, err)
	}
}
