package pgmo_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// observed collects what a WithStatementObserver context reports.
func observed(ctx context.Context) (context.Context, *[]pgmo.ScriptEntry) {
	var got []pgmo.ScriptEntry
	return pgmo.WithStatementObserver(ctx, func(e pgmo.ScriptEntry) { got = append(got, e) }), &got
}

// A statement the server accepted is reported, args bound, with the
// database it ran in; a failed one is not.
func TestStatementObserverReportsExecutedWrites(t *testing.T) {
	f := pgmotest.New(t)
	f.Database("other")
	f.OnExec("DROP SCHEMA", pgmotest.Fail(&pgconn.PgError{Code: "2BP01"}))
	s := f.Server()
	ctx, got := observed(t.Context())

	if _, err := s.Exec(ctx, `UPDATE t SET a = $1`, "it's"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecIn(ctx, "other", `CREATE SCHEMA x`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(ctx, `DROP SCHEMA y`); err == nil {
		t.Fatal("the failing write succeeded")
	}
	want := []pgmo.ScriptEntry{
		{Database: "postgres", SQL: `UPDATE t SET a = 'it''s'`},
		{Database: "other", SQL: `CREATE SCHEMA x`},
	}
	if !slices.Equal(*got, want) {
		t.Errorf("observed %q, want %q", *got, want)
	}
}

// Under WithScript nothing executes, so nothing is observed.
func TestStatementObserverSilentUnderWithScript(t *testing.T) {
	f := pgmotest.New(t)
	s := f.Server()
	ctx, got := observed(t.Context())
	ctx, c := pgmo.WithScript(ctx)
	if _, err := s.Exec(ctx, `CREATE SCHEMA x`); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 0 || c.Len() != 1 {
		t.Errorf("observed %q, captured %d; want nothing observed, one captured", *got, c.Len())
	}
}

// Inside InTransaction the reports wait for COMMIT, and a rolled-back
// transaction reports nothing.
func TestStatementObserverHoldsUntilCommit(t *testing.T) {
	f := pgmotest.New(t)
	s := f.Server()
	ctx, got := observed(t.Context())

	boom := errors.New("boom")
	if err := s.InTransaction(ctx, func(ctx context.Context) error {
		_, _ = s.Exec(ctx, "CREATE SCHEMA rolled")
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("failing fn: %v", err)
	}
	if len(*got) != 0 {
		t.Fatalf("a rolled-back transaction reported %q", *got)
	}

	if err := s.InTransaction(ctx, func(ctx context.Context) error {
		if _, err := s.Exec(ctx, "CREATE SCHEMA a"); err != nil {
			return err
		}
		if len(*got) != 0 {
			t.Errorf("reported %q before COMMIT", *got)
		}
		_, err := s.Exec(ctx, "CREATE SCHEMA b")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var sql []string
	for _, e := range *got {
		sql = append(sql, e.SQL)
	}
	if want := []string{"CREATE SCHEMA a", "CREATE SCHEMA b"}; !slices.Equal(sql, want) {
		t.Errorf("observed %q, want %q", sql, want)
	}
}

// A COMMIT the server answers with ROLLBACK reports nothing.
func TestStatementObserverCommitRolledBack(t *testing.T) {
	f := pgmotest.New(t)
	f.OnExec("commit", pgmotest.Tag("ROLLBACK"))
	s := f.Server()
	ctx, got := observed(t.Context())
	if err := s.InTransaction(ctx, func(ctx context.Context) error {
		_, err := s.Exec(ctx, "CREATE SCHEMA a")
		return err
	}); err == nil {
		t.Fatal("the rolled-back commit succeeded")
	}
	if len(*got) != 0 {
		t.Errorf("observed %q, want nothing", *got)
	}
}

// Observers stack, the outer first; a nil fn adds none.
func TestStatementObserverStacks(t *testing.T) {
	f := pgmotest.New(t)
	s := f.Server()
	var order []string
	ctx := pgmo.WithStatementObserver(t.Context(), func(pgmo.ScriptEntry) { order = append(order, "outer") })
	ctx = pgmo.WithStatementObserver(ctx, nil)
	ctx = pgmo.WithStatementObserver(ctx, func(pgmo.ScriptEntry) { order = append(order, "inner") })
	if _, err := s.Exec(ctx, "CREATE SCHEMA a"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"outer", "inner"}; !slices.Equal(order, want) {
		t.Errorf("order %q, want %q", order, want)
	}
}

// A password never reaches an observer: it sees the placeholder, as a
// script would, even under WithScriptSecrets.
func TestStatementObserverHidesPasswords(t *testing.T) {
	f := pgmotest.New(t)
	f.On("current_setting('scram_iterations'", pgmotest.Rows([]any{"1"}))
	s := f.Server()
	ctx, got := observed(pgmo.WithScriptSecrets(t.Context()))
	if err := s.RoleRef("r").SetPassword(ctx, "s3cr3t-pw"); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("observed %q, want one statement", *got)
	}
	if sql := (*got)[0].SQL; strings.Contains(sql, "SCRAM-SHA-256$") || !strings.Contains(sql, pgmo.PasswordPlaceholder) {
		t.Errorf("observed %q, want the placeholder in place of the verifier", sql)
	}
}
