package pgmo_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// statStatementsSetupTypes are the setup read's column types.
var statStatementsSetupTypes = types(one(pgtype.BoolOID), txt(2), one(pgtype.BoolOID), txt(2), repeat(2, pgtype.BoolOID), txt(1),
	one(pgtype.OIDOID), one(pgtype.BoolOID))

// statStatementsFake answers the setup read in database appdb with row, and
// pg_stat_statements_info with dealloc 9.
func statStatementsFake(t *testing.T, row []any) (*pgmotest.Fake, *pgmotest.Fake) {
	f := pgmotest.New(t)
	other := f.Database("appdb")
	other.On("pg_catalog.pg_extension x", rowsOf(statStatementsSetupTypes, row))
	other.On("pg_stat_statements_info", rowsOf(types(i8(1), tz(1)), []any{int64(9), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}))
	return f, other
}

// The setup read fills every field; Available names what is missing, and a
// missing piece is no error of the read.
func TestStatStatementsSetup(t *testing.T) {
	ready := []any{true, "ext", "1.12", true, "5000", "all", true, false, "auto", uint32(5), true}
	f, other := statStatementsFake(t, ready)
	p, err := f.Server().DatabaseRef("appdb").StatStatements(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Installed || p.Schema != "ext" || p.Version != "1.12" || !p.Preloaded || p.Max != 5000 || p.Track != "all" ||
		!p.TrackUtility || p.TrackPlanning || p.ComputeQueryID != "auto" || p.DatabaseOID != 5 || !p.CanReset || p.Deallocations != 9 || p.StatsReset.IsZero() ||
		p.Available() != nil || p.Database().Name != "appdb" {
		t.Errorf("setup = %+v, available %v", *p, p.Available())
	}
	if q := other.Queries(); len(q) != 2 || !strings.Contains(q[1].Text, "FROM ext.pg_stat_statements_info") {
		t.Errorf("statements: %v", q)
	}

	for _, c := range []struct {
		name string
		row  []any
		is   error
		says string
	}{
		{"not installed", []any{false, "", "", true, "5000", "top", true, true, "auto", uint32(5), true}, pgmo.ErrUnsupported, "CREATE EXTENSION"},
		{"not preloaded", []any{true, "public", "1.10", false, "", "", false, false, "auto", uint32(5), true}, pgmo.ErrUnsupported, "shared_preload_libraries"},
		{"too old", []any{true, "public", "1.7", true, "5000", "top", true, true, "auto", uint32(5), true}, pgmo.ErrUnsupportedVersion, "UPDATE"},
	} {
		f, other := statStatementsFake(t, c.row)
		p, err := f.Server().DatabaseRef("appdb").StatStatements(t.Context())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := p.Available(); !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: Available = %v", c.name, err)
		}
		if _, err := p.Top(t.Context(), pgmo.TopStatementsOptions{}); !errors.Is(err, c.is) {
			t.Errorf("%s: Top = %v", c.name, err)
		}
		if n := len(other.Queries()); n != 1 {
			t.Errorf("%s: %d statements, want the setup read alone", c.name, n)
		}
	}
	if err := f.Server().DatabaseRef("appdb").StatStatementsRef("public").Available(); !errors.Is(err, pgmo.ErrHandleNotLoaded) {
		t.Errorf("a Ref's Available = %v", err)
	}
}

// Top fills every field, blanks the server's placeholder text of a hidden
// statement, and builds its order, filters and limit as bound parameters.
func TestTopStatements(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	ms := time.Millisecond
	f, other := statStatementsFake(t, []any{true, "public", "1.12", true, "5000", "top", true, true, "auto", uint32(5), true})
	colTypes := types(one(pgtype.OIDOID), txt(1), one(pgtype.OIDOID), txt(1), one(pgtype.BoolOID), i8(1), txt(1), one(pgtype.BoolOID),
		i8(1), f8(5), i8(1), f8(5), i8(11), f8(6), i8(4), i8(1), f8(1), i8(1), f8(1), i8(1), f8(1), i8(1), f8(1), i8(1), f8(1), i8(2), tz(3))
	other.On("public.pg_stat_statements($1)", rowsOf(colTypes,
		[]any{uint32(10), "alice", uint32(5), "app", true, int64(-77), "SELECT $1", false,
			int64(1), 2.0, 3.0, 4.0, 5.0, 6.0, int64(7), 8.0, 9.0, 10.0, 11.0, 12.0, int64(13),
			int64(14), int64(15), int64(16), int64(17), int64(18), int64(19), int64(20), int64(21), int64(22), int64(23),
			25.0, 26.0, 27.0, 28.0, 29.0, 30.0,
			int64(31), int64(32), int64(33), int64(34),
			int64(35), 36.0, int64(37), 38.0, int64(39), 40.0, int64(41), 42.0, int64(43), 44.0,
			int64(45), int64(46), t0, t0, t0},
		[]any{uint32(11), "bob", uint32(5), "app", false, int64(0), "<insufficient privilege>", true,
			int64(0), 0.0, 0.0, 0.0, 0.0, 0.0, int64(1), 0.0, 0.0, 0.0, 0.0, 0.0, int64(0),
			int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0),
			0.0, 0.0, 0.0, 0.0, 0.0, 0.0, int64(0), int64(0), int64(0), int64(0),
			int64(0), 0.0, int64(0), 0.0, int64(0), 0.0, int64(0), 0.0, int64(0), 0.0, int64(0), int64(0), nil, nil, t0}))
	p, err := f.Server().DatabaseRef("appdb").StatStatements(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Top(t.Context(), pgmo.TopStatementsOptions{OrderBy: pgmo.StatementsByTempBlocks, Limit: 10,
		DatabaseOID: 5, RoleOID: 10, QueryID: -77, TopLevelOnly: true, OmitText: true})
	if err != nil {
		t.Fatal(err)
	}
	want := pgmo.StatementStats{RoleOID: 10, Role: "alice", DatabaseOID: 5, Database: "app", TopLevel: true, QueryID: -77, Query: "SELECT $1",
		Plans: 1, TotalPlanTime: 2 * ms, MinPlanTime: 3 * ms, MaxPlanTime: 4 * ms, MeanPlanTime: 5 * ms, StddevPlanTime: 6 * ms,
		Calls: 7, TotalExecTime: 8 * ms, MinExecTime: 9 * ms, MaxExecTime: 10 * ms, MeanExecTime: 11 * ms, StddevExecTime: 12 * ms, Rows: 13,
		SharedBlocksHit: 14, SharedBlocksRead: 15, SharedBlocksDirtied: 16, SharedBlocksWritten: 17,
		LocalBlocksHit: 18, LocalBlocksRead: 19, LocalBlocksDirtied: 20, LocalBlocksWritten: 21, TempBlocksRead: 22, TempBlocksWritten: 23,
		SharedBlockReadTime: 25 * ms, SharedBlockWriteTime: 26 * ms, LocalBlockReadTime: 27 * ms, LocalBlockWriteTime: 28 * ms,
		TempBlockReadTime: 29 * ms, TempBlockWriteTime: 30 * ms,
		WALRecords: 31, WALFullPageImages: 32, WALBytes: 33, WALBuffersFull: 34,
		JITFunctions: 35, JITGenerationTime: 36 * ms, JITInliningCount: 37, JITInliningTime: 38 * ms,
		JITOptimizationCount: 39, JITOptimizationTime: 40 * ms, JITEmissionCount: 41, JITEmissionTime: 42 * ms,
		JITDeformCount: 43, JITDeformTime: 44 * ms, ParallelWorkersToLaunch: 45, ParallelWorkersLaunched: 46,
		StatsSince: t0, MinMaxStatsSince: t0, SampledAt: t0}
	if len(got) != 2 || *got[0] != want {
		t.Fatalf("got %d rows; first = %+v\nwant          %+v", len(got), *got[0], want)
	}
	if h := got[1]; !h.DetailsHidden || h.Query != "" || h.QueryID != 0 || h.Calls != 1 || !h.StatsSince.IsZero() {
		t.Errorf("hidden = %+v", *h)
	}
	q := other.Queries()[len(other.Queries())-1]
	for _, part := range []string{" AND s.dbid = $2 AND s.userid = $3 AND s.queryid = $4 AND s.toplevel",
		"ORDER BY s.temp_blks_read + s.temp_blks_written DESC, s.queryid\nLIMIT $5"} {
		if !strings.Contains(q.Text, part) {
			t.Errorf("query lacks %q:\n%s", part, q.Text)
		}
	}
	if q.Arg(0) != false || q.Arg(4) != 10 {
		t.Errorf("args = %v", q.Args)
	}
}

// Bad options are refused before anything is sent.
func TestTopStatementsRefusals(t *testing.T) {
	f, other := statStatementsFake(t, []any{true, "public", "1.8", true, "5000", "top", true, true, "auto", uint32(5), true})
	p, err := f.Server().DatabaseRef("appdb").StatStatements(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		opts pgmo.TopStatementsOptions
		is   error
	}{
		{pgmo.TopStatementsOptions{OrderBy: pgmo.StatementOrder(99)}, pgmo.ErrInvalidRequest},
		{pgmo.TopStatementsOptions{Limit: -1}, pgmo.ErrInvalidRequest},
		{pgmo.TopStatementsOptions{TopLevelOnly: true}, pgmo.ErrUnsupportedVersion},
	} {
		before := len(other.Queries())
		if _, err := p.Top(t.Context(), c.opts); !errors.Is(err, c.is) {
			t.Errorf("%+v: %v, want %v", c.opts, err, c.is)
		}
		if len(other.Queries()) != before {
			t.Errorf("%+v: sent a statement", c.opts)
		}
	}
	if err := p.Reset(t.Context(), pgmo.StatementReset{MinMaxOnly: true}); !errors.Is(err, pgmo.ErrUnsupportedVersion) {
		t.Errorf("MinMaxOnly on 1.8: %v", err)
	}
	if err := f.Server().DatabaseRef("appdb").StatStatementsRef("").Reset(t.Context(), pgmo.StatementReset{}); !errors.Is(err, pgmo.ErrInvalidRequest) {
		t.Errorf("Reset with no schema: %v", err)
	}
}

// Reset names the function in the extension's schema, quoted, and binds
// the selection.
func TestScriptStatStatementsWrites(t *testing.T) {
	f := pgmotest.New(t)
	d := f.Server().DatabaseRef("appdb")
	runScriptCasesIn(t, f, "appdb", []scriptCase{
		{"reset all", func(ctx context.Context) error {
			return d.StatStatementsRef("public").Reset(ctx, pgmo.StatementReset{})
		}, `SELECT public.pg_stat_statements_reset(0::pg_catalog.oid, 0::pg_catalog.oid, 0::bigint)`},
		{"reset one", func(ctx context.Context) error {
			return d.StatStatementsRef("Ext").Reset(ctx, pgmo.StatementReset{RoleOID: 10, DatabaseOID: 5, QueryID: -77})
		}, `SELECT "Ext".pg_stat_statements_reset(10::pg_catalog.oid, 5::pg_catalog.oid, (-77)::bigint)`},
		{"min/max only", func(ctx context.Context) error {
			return d.StatStatementsRef("public").Reset(ctx, pgmo.StatementReset{QueryID: 7, MinMaxOnly: true})
		}, `SELECT public.pg_stat_statements_reset(0::pg_catalog.oid, 0::pg_catalog.oid, 7::bigint, true)`},
	})
}
