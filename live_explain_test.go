//go:build livedb

package pgmo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo/pgsql"
)

// TestLiveExplain explains statements on a table of its own: the estimated
// plan; an analyzed UPDATE rolled back, then kept; the same inside
// InTransaction, where a savepoint undoes it and a failing statement leaves
// the transaction usable; a generic plan of text holding $1 (16+); the
// planner's memory and serialization (17+); and a cancelled run. P6.5.
func TestLiveExplain(t *testing.T) {
	admin, ctx, done := liveDB(t)
	t.Cleanup(done)
	schema := fmt.Sprintf("pgmo_live_explain_%d", time.Now().UnixNano())
	qs := pgsql.QuoteIdent(schema)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+qs+"; CREATE TABLE "+qs+".t (id integer PRIMARY KEY, v integer); "+
		"INSERT INTO "+qs+".t SELECT g, 0 FROM pg_catalog.generate_series(1, 1000) g; ANALYZE "+qs+".t"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+qs+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})

	s, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, ApplicationName: "pgmo - live explain"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	db := s.DatabaseRef(s.CurrentDatabase())
	sum := func() (n int64) {
		t.Helper()
		if err := admin.QueryRow(ctx, "SELECT pg_catalog.sum(v) FROM "+qs+".t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	update := "UPDATE " + qs + ".t SET v = v + 1 WHERE id <= 10;"

	// The estimated plan: nothing runs, no actual figures.
	r, err := db.Explain(ctx, "SELECT * FROM "+qs+".t WHERE id = 5", ExplainOptions{Verbose: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Plans) != 1 || r.Plans[0].Plan.Analyzed || r.RolledBack || r.Plans[0].Plan.IndexName != "t_pkey" || r.Plans[0].Plan.Schema != schema {
		t.Errorf("estimated: %+v %+v", r, r.Plans[0].Plan)
	}
	if !strings.Contains(string(r.JSON), `"Node Type": "Index Scan"`) {
		t.Errorf("JSON: %s", r.JSON)
	}

	// ANALYZE runs the UPDATE and rolls it back.
	r, err = db.Explain(ctx, update, ExplainOptions{Analyze: true, Buffers: true, WAL: true, Timing: true, Summary: true})
	if err != nil {
		t.Fatal(err)
	}
	p := r.Plans[0]
	if !r.RolledBack || !p.Plan.Analyzed || p.Plan.NodeType != "ModifyTable" || p.Plan.Plans[0].ActualRows != 10 || p.ExecutionTime <= 0 {
		t.Errorf("analyzed: %+v %+v", r, p.Plan)
	}
	if wal, ok := p.Plan.Properties.Get("WAL Records"); !ok || wal == "0" {
		t.Errorf("analyzed: WAL Records %v", wal)
	}
	if n := sum(); n != 0 {
		t.Errorf("after a rolled-back ANALYZE the sum is %d", n)
	}

	// Without BUFFERS no buffers are reported, though 18 would by default.
	r, err = db.Explain(ctx, update, ExplainOptions{Analyze: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Plans[0].Plan.Properties.Get("Shared Hit Blocks"); ok {
		t.Errorf("buffers reported without Buffers")
	}

	// KeepEffects commits it.
	if _, err := db.Explain(ctx, update, ExplainOptions{Analyze: true, KeepEffects: true}); err != nil {
		t.Fatal(err)
	}
	if n := sum(); n != 10 {
		t.Errorf("after a kept ANALYZE the sum is %d", n)
	}

	// Inside InTransaction: a savepoint undoes the ANALYZE, a failing
	// statement leaves the transaction usable, and a kept one commits with
	// it.
	err = s.InTransaction(ctx, func(ctx context.Context) error {
		if _, err := db.Explain(ctx, update, ExplainOptions{Analyze: true}); err != nil {
			return err
		}
		var pe *pgconn.PgError
		if _, err := db.Explain(ctx, "SELECT 1 / (v - v) FROM "+qs+".t", ExplainOptions{Analyze: true}); !errors.As(err, &pe) || pe.Code != "22012" {
			return fmt.Errorf("division by zero: %v", err)
		}
		if _, err := db.Explain(ctx, update, ExplainOptions{Analyze: true, KeepEffects: true}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := sum(); n != 20 {
		t.Errorf("after InTransaction the sum is %d, want 20", n)
	}

	// A second statement is refused, and nothing runs.
	if _, err := db.Explain(ctx, "SELECT 1; "+update, ExplainOptions{Analyze: true, KeepEffects: true}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("two statements: %v", err)
	}
	if n := sum(); n != 20 {
		t.Errorf("after the refused text the sum is %d", n)
	}

	// A generic plan keeps $1 a parameter (16+).
	r, err = db.Explain(ctx, "SELECT v FROM "+qs+".t WHERE id = $1", ExplainOptions{GenericPlan: true})
	switch {
	case before(int(s.version), PostgreSQL16):
		if !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("generic plan on %s: %v", s.version, err)
		}
	case err != nil:
		t.Errorf("generic plan: %v", err)
	default:
		if cond, _ := r.Plans[0].Plan.Properties.Get("Index Cond"); cond != "(id = $1)" {
			t.Errorf("generic plan: Index Cond %v", cond)
		}
	}

	// The planner's memory and serialization (17+).
	r, err = db.Explain(ctx, "SELECT * FROM "+qs+".t", ExplainOptions{Analyze: true, Memory: true, Serialize: ExplainSerializeBinary})
	switch {
	case before(int(s.version), PostgreSQL17):
		if !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("memory on %s: %v", s.version, err)
		}
	case err != nil:
		t.Errorf("memory: %v", err)
	default:
		ser, _ := r.Plans[0].Properties.Get("Serialization")
		planning, _ := r.Plans[0].Properties.Get("Planning")
		format, _ := ser.(PlanProperties).Get("Format")
		if _, ok := planning.(PlanProperties).Get("Memory Used"); !ok || format != "binary" {
			t.Errorf("memory: %v %v", planning, ser)
		}
	}

	// A cancelled ANALYZE stops the statement and keeps the session.
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = db.Explain(cctx, "SELECT pg_catalog.pg_sleep(30)", ExplainOptions{Analyze: true})
	if !IsQueryCanceled(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := db.Explain(ctx, "SELECT 1", ExplainOptions{}); err != nil {
		t.Errorf("after the cancel: %v", err)
	}
}
