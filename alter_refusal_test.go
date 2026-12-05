package pgmo_test

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// The option, tablespace and routine alters refuse what cannot be written
// before anything is sent, wrapping ErrInvalidRequest.
func TestAlterRefusals(t *testing.T) {
	f := pgmotest.New(t)
	d := f.Server().DatabaseRef("app")
	tb := d.TableRef("app", "t")
	mv := d.MaterializedViewRef("app", "mv")
	v := d.ViewRef("app", "v")
	fn := d.FunctionRef("app", "f", nil)
	pr := d.ProcedureRef("app", "p", nil)
	cases := map[string]func(context.Context) error{
		"table no options":         func(ctx context.Context) error { return tb.SetOptions(ctx) },
		"table no reset":           func(ctx context.Context) error { return tb.ResetOptions(ctx) },
		"table bad option name":    func(ctx context.Context) error { return tb.ResetOptions(ctx, "a.b.c") },
		"table no tablespace":      func(ctx context.Context) error { return tb.SetTablespace(ctx, "") },
		"index no name":            func(ctx context.Context) error { return tb.SetIndexTablespace(ctx, "", "ts") },
		"index no options":         func(ctx context.Context) error { return tb.SetIndexOptions(ctx, "i") },
		"matview no reset":         func(ctx context.Context) error { return mv.ResetOptions(ctx) },
		"matview index no options": func(ctx context.Context) error { return mv.ResetIndexOptions(ctx, "i") },
		"view unknown check": func(ctx context.Context) error {
			return v.Alter(ctx, pgmo.ViewChanges{CheckOption: new(pgmo.ViewCheckOption("x"))})
		},
		"function zero cost":     func(ctx context.Context) error { return fn.Alter(ctx, pgmo.FunctionChanges{Cost: new(0.0)}) },
		"function NaN rows":      func(ctx context.Context) error { return fn.Alter(ctx, pgmo.FunctionChanges{Rows: new(math.NaN())}) },
		"function infinite cost": func(ctx context.Context) error { return fn.Alter(ctx, pgmo.FunctionChanges{Cost: new(math.Inf(1))}) },
		"function volatility": func(ctx context.Context) error {
			return fn.Alter(ctx, pgmo.FunctionChanges{Volatility: pgmo.Volatility("x")})
		},
		"function parallel": func(ctx context.Context) error {
			return fn.Alter(ctx, pgmo.FunctionChanges{Parallel: pgmo.ParallelSafety("x")})
		},
		"function no value":      func(ctx context.Context) error { return fn.SetParameter(ctx, "work_mem") },
		"function no parameter":  func(ctx context.Context) error { return fn.ResetParameter(ctx, "") },
		"procedure no parameter": func(ctx context.Context) error { return pr.SetParameter(ctx, "", "1") },
		"aggregate no new name":  func(ctx context.Context) error { return d.AggregateRef("app", "a", nil).Rename(ctx, "") },
		"statistics no name":     func(ctx context.Context) error { return d.StatisticsObjectRef("app", "").Drop(ctx, pgmo.DropOptions{}) },
		"rule no name":           func(ctx context.Context) error { return d.RuleRef("app", "v", "").Drop(ctx, pgmo.DropOptions{}) },
		"rule no relation":       func(ctx context.Context) error { return d.RuleRef("app", "", "r").Rename(ctx, "x") },
		"wrapper no name":        func(ctx context.Context) error { return d.ForeignDataWrapperRef("").Drop(ctx, pgmo.DropOptions{}) },
		"wrapper no new name":    func(ctx context.Context) error { return d.ForeignDataWrapperRef("w").Rename(ctx, "") },
		"foreign table no name":  func(ctx context.Context) error { return d.ForeignTableRef("app", "").Drop(ctx, pgmo.DropOptions{}) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			before := len(f.Database("app").Queries())
			if err := call(t.Context()); !errors.Is(err, pgmo.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
			if n := len(f.Database("app").Queries()) - before; n != 0 {
				t.Errorf("sent %d statements before refusing", n)
			}
		})
	}
	// An empty change sends nothing and succeeds.
	for name, call := range map[string]func(context.Context) error{
		"function":  func(ctx context.Context) error { return fn.Alter(ctx, pgmo.FunctionChanges{}) },
		"procedure": func(ctx context.Context) error { return pr.Alter(ctx, pgmo.ProcedureChanges{}) },
		"view":      func(ctx context.Context) error { return v.Alter(ctx, pgmo.ViewChanges{}) },
	} {
		ctx, script := pgmo.WithScript(t.Context())
		if err := call(ctx); err != nil || script.Len() != 0 {
			t.Errorf("%s: empty change: err %v, %d statements", name, err, script.Len())
		}
	}
}
