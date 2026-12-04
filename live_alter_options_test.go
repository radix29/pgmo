//go:build livedb

package pgmo

import (
	"slices"
	"testing"
)

// TestLivePropertyAlters drives the option, tablespace and routine alters
// pgMS's Table, Index, View and Function Properties write (P8.5c) against a
// throwaway database, each read back from the catalog.
func TestLivePropertyAlters(t *testing.T) {
	l := newLiveObjectWrites(t)
	l.exec(`CREATE SCHEMA "S p"`)
	l.exec(`CREATE TABLE "S p"."T t" (id integer PRIMARY KEY, b text)`)
	l.exec(`CREATE INDEX "I x" ON "S p"."T t" (b)`)
	l.exec(`CREATE MATERIALIZED VIEW "S p".mv AS SELECT 1 AS id`)
	l.exec(`CREATE INDEX mvi ON "S p".mv (id)`)
	l.exec(`CREATE VIEW "S p".v AS SELECT id FROM "S p"."T t" WITH LOCAL CHECK OPTION`)
	l.exec(`CREATE FUNCTION "S p".f(a integer) RETURNS SETOF integer LANGUAGE sql AS 'SELECT a'`)
	l.exec(`CREATE PROCEDURE "S p".p() LANGUAGE sql AS 'SELECT 1'`)

	opts := func(rel string) string {
		t.Helper()
		return l.scalar(`SELECT coalesce(array_to_string(reloptions, ','), '') FROM pg_catalog.pg_class WHERE oid = $1::pg_catalog.regclass`, rel)
	}
	tb := l.d.TableRef("S p", "T t")
	l.ok("table set options", tb.SetOptions(l.ctx, ParameterSetting{Name: "fillfactor", Value: "70"},
		ParameterSetting{Name: "toast.autovacuum_enabled", Value: "off"}))
	got, err := l.d.TableByName(l.ctx, "S p", "T t")
	l.ok("table read", err)
	if want := []ParameterSetting{{"fillfactor", "70"}, {"toast.autovacuum_enabled", "off"}}; !slices.Equal(got.Options, want) {
		t.Errorf("table options %v, want %v", got.Options, want)
	}
	l.ok("table reset options", tb.ResetOptions(l.ctx, "fillfactor", "toast.autovacuum_enabled"))
	if o := opts(`"S p"."T t"`); o != "" {
		t.Errorf("table options after reset: %v", o)
	}
	l.ok("table tablespace", tb.SetTablespace(l.ctx, "pg_default"))
	l.wantCode("table unknown option", tb.SetOptions(l.ctx, ParameterSetting{Name: "nope", Value: "1"}), "22023")

	l.ok("index options", tb.SetIndexOptions(l.ctx, "I x", ParameterSetting{Name: "fillfactor", Value: "60"}))
	idx, err := got.Indexes(l.ctx)
	l.ok("indexes", err)
	i := slices.IndexFunc(idx, func(x *Index) bool { return x.Name == "I x" })
	if i < 0 || !slices.Equal(idx[i].Options, []ParameterSetting{{"fillfactor", "60"}}) {
		t.Errorf("index options: %+v", idx)
	}
	l.ok("index reset", tb.ResetIndexOptions(l.ctx, "I x", "fillfactor"))
	if o := opts(`"S p"."I x"`); o != "" {
		t.Errorf("index options after reset: %v", o)
	}
	l.ok("index tablespace", tb.SetIndexTablespace(l.ctx, "I x", "pg_default"))

	mv := l.d.MaterializedViewRef("S p", "mv")
	l.ok("matview options", mv.SetOptions(l.ctx, ParameterSetting{Name: "autovacuum_enabled", Value: "false"}))
	m, err := l.d.MaterializedViewByName(l.ctx, "S p", "mv")
	l.ok("matview read", err)
	if !slices.Equal(m.Options, []ParameterSetting{{"autovacuum_enabled", "false"}}) {
		t.Errorf("matview options %v", m.Options)
	}
	l.ok("matview reset", mv.ResetOptions(l.ctx, "autovacuum_enabled"))
	l.ok("matview tablespace", mv.SetTablespace(l.ctx, "pg_default"))
	l.ok("matview index options", mv.SetIndexOptions(l.ctx, "mvi", ParameterSetting{Name: "fillfactor", Value: "80"}))
	l.ok("matview index reset", mv.ResetIndexOptions(l.ctx, "mvi", "fillfactor"))
	l.ok("matview index tablespace", mv.SetIndexTablespace(l.ctx, "mvi", "pg_default"))

	v := l.d.ViewRef("S p", "v")
	l.ok("view alter", v.Alter(l.ctx, ViewChanges{SecurityBarrier: new(true), SecurityInvoker: new(true)}))
	l.ok("view alter, no check", v.Alter(l.ctx, ViewChanges{CheckOption: new(CheckOptionNone)}))
	vr, err := l.d.ViewByName(l.ctx, "S p", "v")
	l.ok("view read", err)
	if vr.CheckOption != CheckOptionNone || !vr.SecurityBarrier || !vr.SecurityInvoker {
		t.Errorf("view after alter: check %q barrier %v invoker %v", vr.CheckOption, vr.SecurityBarrier, vr.SecurityInvoker)
	}
	l.ok("view alter, cascaded", v.Alter(l.ctx, ViewChanges{CheckOption: new(CheckOptionCascaded), SecurityInvoker: new(false)}))
	vr, err = l.d.ViewByName(l.ctx, "S p", "v")
	l.ok("view read", err)
	if vr.CheckOption != CheckOptionCascaded || vr.SecurityInvoker {
		t.Errorf("view after second alter: check %q invoker %v", vr.CheckOption, vr.SecurityInvoker)
	}

	fn := l.d.FunctionRef("S p", "f", []string{"integer"})
	l.ok("function alter", fn.Alter(l.ctx, FunctionChanges{Volatility: VolatilityStable, Strict: new(true),
		SecurityDefiner: new(true), Parallel: ParallelRestricted, Cost: new(7.5), Rows: new(42.0)}))
	l.ok("function set", fn.SetParameter(l.ctx, "search_path", "S p", "$user"))
	l.ok("function set 2", fn.SetParameter(l.ctx, "work_mem", "64MB"))
	l.ok("function reset", fn.ResetParameter(l.ctx, "work_mem"))
	fr, err := l.d.FunctionByName(l.ctx, "S p", "f", nil)
	l.ok("function read", err)
	if fr.Volatility != VolatilityStable || !fr.Strict || !fr.SecurityDefiner || fr.Parallel != ParallelRestricted ||
		fr.Cost != 7.5 || fr.Rows != 42 {
		t.Errorf("function after alter: %+v", fr)
	}
	if len(fr.Settings) != 1 || fr.Settings[0].Name != "search_path" || !slices.Equal(fr.Settings[0].Values(), []string{"S p", "$user"}) {
		t.Errorf("function settings %v", fr.Settings)
	}
	l.ok("function inverses", fn.Alter(l.ctx, FunctionChanges{Strict: new(false), SecurityDefiner: new(false)}))
	fr, err = l.d.FunctionByName(l.ctx, "S p", "f", nil)
	l.ok("function read", err)
	if fr.Strict || fr.SecurityDefiner {
		t.Errorf("function after inverses: strict %v definer %v", fr.Strict, fr.SecurityDefiner)
	}
	l.exec(`CREATE FUNCTION "S p".g() RETURNS integer LANGUAGE sql AS 'SELECT 1'`)
	l.wantCode("rows on a scalar function", l.d.FunctionRef("S p", "g", nil).Alter(l.ctx, FunctionChanges{Rows: new(5.0)}), "22023")

	pr := l.d.ProcedureRef("S p", "p", nil)
	l.ok("procedure alter", pr.Alter(l.ctx, ProcedureChanges{SecurityDefiner: new(true)}))
	l.ok("procedure set", pr.SetParameter(l.ctx, "lock_timeout", "1s"))
	prr, err := l.d.ProcedureByName(l.ctx, "S p", "p", nil)
	l.ok("procedure read", err)
	if !prr.SecurityDefiner || !slices.Equal(prr.Settings, []ParameterSetting{{"lock_timeout", "1s"}}) {
		t.Errorf("procedure after alter: definer %v settings %v", prr.SecurityDefiner, prr.Settings)
	}
	l.ok("procedure reset", pr.ResetParameter(l.ctx, "lock_timeout"))
}
