package pgmo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// The statements of P6.6's maintenance — VACUUM, ANALYZE, REINDEX and
// CLUSTER — whole, each captured as run in its database's own session.
func TestScriptMaintenanceWrites(t *testing.T) {
	f := pgmotest.New(t)
	d := f.Server().DatabaseRef(hostileDB)
	tb := d.TableRef(`My "S"`, "user")
	mv := d.MaterializedViewRef(`My "S"`, "user")
	every := pgmo.VacuumOptions{Freeze: true, Analyze: true, DisablePageSkipping: true, SkipLocked: true,
		IndexCleanup: pgmo.IndexCleanupOff, ProcessToast: new(false), Truncate: new(true), Parallel: new(0)}
	two := []pgmo.MaintenanceTarget{{Schema: `My "S"`, Name: "user", Columns: []string{"a", `B"b`}}, {Schema: "app", Name: "t"}}

	runScriptCasesIn(t, f, hostileDB, []scriptCase{
		// VACUUM
		{"vacuum database", func(ctx context.Context) error { return d.Vacuum(ctx, pgmo.VacuumOptions{}) }, `VACUUM`},
		{"vacuum full freeze analyze", func(ctx context.Context) error {
			return d.Vacuum(ctx, pgmo.VacuumOptions{Full: true, Freeze: true, Analyze: true})
		}, `VACUUM (FULL, FREEZE, ANALYZE)`},
		{"vacuum every option, two targets", func(ctx context.Context) error { return d.Vacuum(ctx, every, two...) },
			`VACUUM (FREEZE, ANALYZE, DISABLE_PAGE_SKIPPING, SKIP_LOCKED, INDEX_CLEANUP OFF, PROCESS_TOAST false, TRUNCATE true, PARALLEL 0)` +
				` "My ""S"""."user" (a, "B""b"), app.t`},
		{"vacuum index cleanup auto, parallel", func(ctx context.Context) error {
			return d.Vacuum(ctx, pgmo.VacuumOptions{IndexCleanup: pgmo.IndexCleanupAuto, Parallel: new(4)})
		}, `VACUUM (INDEX_CLEANUP AUTO, PARALLEL 4)`},
		{"vacuum full keeps toast", func(ctx context.Context) error {
			return d.Vacuum(ctx, pgmo.VacuumOptions{Full: true, ProcessToast: new(true), IndexCleanup: pgmo.IndexCleanupOn})
		}, `VACUUM (FULL, INDEX_CLEANUP ON, PROCESS_TOAST true)`},
		{"table vacuum", func(ctx context.Context) error { return tb.Vacuum(ctx, pgmo.VacuumOptions{}) }, `VACUUM "My ""S"""."user"`},
		{"matview vacuum full", func(ctx context.Context) error { return mv.Vacuum(ctx, pgmo.VacuumOptions{Full: true}) },
			`VACUUM (FULL) "My ""S"""."user"`},

		// ANALYZE
		{"analyze database", func(ctx context.Context) error { return d.Analyze(ctx, pgmo.AnalyzeOptions{}) }, `ANALYZE`},
		{"analyze two targets, skip locked", func(ctx context.Context) error {
			return d.Analyze(ctx, pgmo.AnalyzeOptions{SkipLocked: true}, two...)
		}, `ANALYZE (SKIP_LOCKED) "My ""S"""."user" (a, "B""b"), app.t`},
		{"table analyze", func(ctx context.Context) error { return tb.Analyze(ctx, pgmo.AnalyzeOptions{}) }, `ANALYZE "My ""S"""."user"`},
		{"matview analyze", func(ctx context.Context) error { return mv.Analyze(ctx, pgmo.AnalyzeOptions{SkipLocked: true}) },
			`ANALYZE (SKIP_LOCKED) "My ""S"""."user"`},

		// REINDEX
		{"reindex database", func(ctx context.Context) error { return d.Reindex(ctx, pgmo.ReindexOptions{}) },
			`REINDEX DATABASE "My ""DB"""`},
		{"reindex database concurrently, tablespace", func(ctx context.Context) error {
			return d.Reindex(ctx, pgmo.ReindexOptions{Concurrently: true, Tablespace: `T"s`})
		}, `REINDEX (TABLESPACE "T""s") DATABASE CONCURRENTLY "My ""DB"""`},
		{"reindex system", func(ctx context.Context) error { return d.ReindexSystem(ctx) }, `REINDEX SYSTEM "My ""DB"""`},
		{"reindex schema", func(ctx context.Context) error { return d.ReindexSchema(ctx, `My "S"`, pgmo.ReindexOptions{}) },
			`REINDEX SCHEMA "My ""S"""`},
		{"table reindex concurrently", func(ctx context.Context) error {
			return tb.Reindex(ctx, pgmo.ReindexOptions{Concurrently: true})
		}, `REINDEX TABLE CONCURRENTLY "My ""S"""."user"`},
		{"table reindex index, tablespace", func(ctx context.Context) error {
			return tb.ReindexIndex(ctx, `I"x`, pgmo.ReindexOptions{Tablespace: "pg_default"})
		}, `REINDEX (TABLESPACE pg_default) INDEX "My ""S"""."I""x"`},
		{"matview reindex", func(ctx context.Context) error { return mv.Reindex(ctx, pgmo.ReindexOptions{}) },
			`REINDEX TABLE "My ""S"""."user"`},
		{"matview reindex index concurrently", func(ctx context.Context) error {
			return mv.ReindexIndex(ctx, "user", pgmo.ReindexOptions{Concurrently: true})
		}, `REINDEX INDEX CONCURRENTLY "My ""S"""."user"`},

		// CLUSTER
		{"cluster database", func(ctx context.Context) error { return d.Cluster(ctx) }, `CLUSTER`},
		{"table cluster", func(ctx context.Context) error { return tb.Cluster(ctx, pgmo.ClusterOptions{}) }, `CLUSTER "My ""S"""."user"`},
		{"table cluster using", func(ctx context.Context) error { return tb.Cluster(ctx, pgmo.ClusterOptions{Index: `I"x`}) },
			`CLUSTER "My ""S"""."user" USING "I""x"`},
		{"matview cluster using", func(ctx context.Context) error { return mv.Cluster(ctx, pgmo.ClusterOptions{Index: "user"}) },
			`CLUSTER "My ""S"""."user" USING "user"`},
	})
}

// What the server would reject, and requests missing a name, are refused
// before anything is sent.
func TestMaintenanceRefusals(t *testing.T) {
	f := pgmotest.New(t)
	d := f.Server().DatabaseRef("app")
	tb := d.TableRef("app", "t")
	inv, sch := pgmo.ErrInvalidRequest, pgmo.ErrSchemaRequired
	vacuum := func(o pgmo.VacuumOptions, targets ...pgmo.MaintenanceTarget) func(context.Context) error {
		return func(ctx context.Context) error { return d.Vacuum(ctx, o, targets...) }
	}
	runRefusals(t, f, []refusalCase{
		{"vacuum full, disable page skipping", vacuum(pgmo.VacuumOptions{Full: true, DisablePageSkipping: true}), inv},
		{"vacuum full, parallel", vacuum(pgmo.VacuumOptions{Full: true, Parallel: new(2)}), inv},
		{"vacuum full, no toast", vacuum(pgmo.VacuumOptions{Full: true, ProcessToast: new(false)}), inv},
		{"vacuum parallel negative", vacuum(pgmo.VacuumOptions{Parallel: new(-1)}), inv},
		{"vacuum parallel too many", vacuum(pgmo.VacuumOptions{Parallel: new(1025)}), inv},
		{"vacuum index cleanup unknown", vacuum(pgmo.VacuumOptions{IndexCleanup: "MAYBE"}), inv},
		{"vacuum columns without analyze", vacuum(pgmo.VacuumOptions{}, pgmo.MaintenanceTarget{Schema: "app", Name: "t", Columns: []string{"a"}}), inv},
		{"vacuum target without schema", vacuum(pgmo.VacuumOptions{}, pgmo.MaintenanceTarget{Name: "t"}), sch},
		{"vacuum target without name", vacuum(pgmo.VacuumOptions{}, pgmo.MaintenanceTarget{Schema: "app"}), inv},
		{"vacuum empty column", vacuum(pgmo.VacuumOptions{Analyze: true}, pgmo.MaintenanceTarget{Schema: "app", Name: "t", Columns: []string{""}}), inv},
		{"analyze target without schema", func(ctx context.Context) error {
			return d.Analyze(ctx, pgmo.AnalyzeOptions{}, pgmo.MaintenanceTarget{Name: "t"})
		}, sch},
		{"table vacuum without schema", func(ctx context.Context) error { return d.TableRef("", "t").Vacuum(ctx, pgmo.VacuumOptions{}) }, sch},
		{"table analyze without schema", func(ctx context.Context) error { return d.TableRef("", "t").Analyze(ctx, pgmo.AnalyzeOptions{}) }, sch},
		{"matview vacuum without schema", func(ctx context.Context) error {
			return d.MaterializedViewRef("", "m").Vacuum(ctx, pgmo.VacuumOptions{})
		}, sch},
		{"reindex schema without one", func(ctx context.Context) error { return d.ReindexSchema(ctx, "", pgmo.ReindexOptions{}) }, sch},
		{"table reindex without schema", func(ctx context.Context) error { return d.TableRef("", "t").Reindex(ctx, pgmo.ReindexOptions{}) }, sch},
		{"reindex index without name", func(ctx context.Context) error { return tb.ReindexIndex(ctx, "", pgmo.ReindexOptions{}) }, inv},
		{"table cluster without schema", func(ctx context.Context) error { return d.TableRef("", "t").Cluster(ctx, pgmo.ClusterOptions{}) }, sch},
	})
}

// What PostgreSQL runs only outside a transaction block is refused inside
// InTransaction before anything is sent, scripting or not; the rest runs on
// the transaction.
func TestMaintenanceInTransaction(t *testing.T) {
	f := pgmotest.New(t)
	s := f.Server()
	d := s.DatabaseRef(pgmotest.DefaultDatabase)
	tb := d.TableRef("app", "t")
	mv := d.MaterializedViewRef("app", "m")
	conc := pgmo.ReindexOptions{Concurrently: true}
	refused := map[string]func(context.Context) error{
		"vacuum database":            func(ctx context.Context) error { return d.Vacuum(ctx, pgmo.VacuumOptions{}) },
		"vacuum table":               func(ctx context.Context) error { return tb.Vacuum(ctx, pgmo.VacuumOptions{}) },
		"vacuum matview":             func(ctx context.Context) error { return mv.Vacuum(ctx, pgmo.VacuumOptions{}) },
		"reindex database":           func(ctx context.Context) error { return d.Reindex(ctx, pgmo.ReindexOptions{}) },
		"reindex system":             func(ctx context.Context) error { return d.ReindexSystem(ctx) },
		"reindex schema":             func(ctx context.Context) error { return d.ReindexSchema(ctx, "app", pgmo.ReindexOptions{}) },
		"reindex table concurrently": func(ctx context.Context) error { return tb.Reindex(ctx, conc) },
		"reindex index concurrently": func(ctx context.Context) error { return tb.ReindexIndex(ctx, "i", conc) },
		"reindex matview concurrently": func(ctx context.Context) error {
			return mv.Reindex(ctx, conc)
		},
		"cluster database": func(ctx context.Context) error { return d.Cluster(ctx) },
	}
	for name, call := range refused {
		for _, scripting := range []bool{false, true} {
			ctx := t.Context()
			if scripting {
				ctx, _ = pgmo.WithScript(ctx)
			}
			before := len(f.Queries())
			var inner error
			_ = s.InTransaction(ctx, func(ctx context.Context) error {
				inner = call(ctx)
				return inner
			})
			if !errors.Is(inner, pgmo.ErrUnsupported) {
				t.Errorf("%s (scripting %v): %v, want ErrUnsupported", name, scripting, inner)
			}
			for _, q := range f.Queries()[before:] {
				if q.Kind == pgmotest.KindExec && q.Text != "begin" && q.Text != "rollback" {
					t.Errorf("%s: sent %q", name, q.Text)
				}
			}
		}
	}

	before := len(f.Queries())
	err := s.InTransaction(t.Context(), func(ctx context.Context) error {
		return errors.Join(
			d.Analyze(ctx, pgmo.AnalyzeOptions{}),
			tb.Analyze(ctx, pgmo.AnalyzeOptions{}),
			tb.Reindex(ctx, pgmo.ReindexOptions{}),
			tb.ReindexIndex(ctx, "i", pgmo.ReindexOptions{}),
			mv.Reindex(ctx, pgmo.ReindexOptions{}),
			tb.Cluster(ctx, pgmo.ClusterOptions{Index: "i"}),
			mv.Cluster(ctx, pgmo.ClusterOptions{}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	var stmts int
	for _, q := range f.Queries()[before:] {
		if q.Tx == 0 {
			t.Errorf("%q ran outside the transaction", q.Text)
		}
		if q.Kind == pgmotest.KindExec && q.Text != "begin" && q.Text != "commit" {
			stmts++
		}
	}
	if stmts != 7 {
		t.Errorf("sent %d statements on the transaction, want 7", stmts)
	}
}
