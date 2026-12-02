package pgmo

// setting_write.go changes the server's configuration: ALTER SYSTEM SET and
// RESET, which rewrite postgresql.auto.conf in the data directory, and
// pg_reload_conf, which tells the server to read its files again — the
// counterparts of gosmo's ConfigurationOption.SetValue and
// Server.Reconfigure. The reads are in setting.go. P6.8.
//
// ALTER SYSTEM changes nothing in effect: the value is in the file at once
// (FileSettings shows it) and is applied by the next reload, or for a
// parameter of ContextPostmaster by the next restart. So no write here
// mirrors onto a Setting: read it again after ReloadConfiguration.
//
// ALTER SYSTEM cannot run in a transaction block: under InTransaction it is
// refused before anything is sent (refuseInTx). It needs a superuser or
// ALTER SYSTEM granted on the parameter (Setting.CanAlterSystem), and from
// 17 allow_alter_system on.

import (
	"context"
	"fmt"

	"github.com/radix29/pgmo/pgsql"
)

// AlterSystemSet writes the parameter's value into postgresql.auto.conf:
// ALTER SYSTEM SET name = 'value'[, …]. Each value is a string literal the
// server parses as the parameter's type ('64MB', 'on'), and checks before it
// writes anything; several set a list parameter one element each
// (search_path: "$user", public), as Values splits a read one, so a Setting
// is written back with AlterSystemSet(ctx, st.Values()...).
//
// The value takes effect at the next ReloadConfiguration, or restart for
// ContextPostmaster; nothing is mirrored onto the handle.
func (st *Setting) AlterSystemSet(ctx context.Context, values ...string) error {
	if st.Name == "" {
		return invalidf("pgmo: alter system set: no parameter name")
	}
	op := "alter system set " + pgsql.QuoteIdent(st.Name)
	if len(values) == 0 {
		return invalidf("pgmo: %s: no value; AlterSystemReset removes one", op)
	}
	if err := refuseInTx(ctx, st.server, op); err != nil {
		return err
	}
	if _, err := st.server.exec(ctx, "ALTER SYSTEM SET "+parameterAssignment(st.Name, values)); err != nil {
		return fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return nil
}

// AlterSystemReset removes the parameter's line from postgresql.auto.conf
// (ALTER SYSTEM RESET name), so postgresql.conf's value, or the built-in
// one, applies from the next reload. Removing one that is not there
// succeeds.
//
// A parameter of ContextPostmaster whose PendingRestart a reload set stays
// pending after the reset until a restart (the server compares only the
// lines in the files); writing its running value back with AlterSystemSet
// and reloading before the reset clears it.
func (st *Setting) AlterSystemReset(ctx context.Context) error {
	if st.Name == "" {
		return invalidf("pgmo: alter system reset: no parameter name")
	}
	op := "alter system reset " + pgsql.QuoteIdent(st.Name)
	if err := refuseInTx(ctx, st.server, op); err != nil {
		return err
	}
	if _, err := st.server.exec(ctx, "ALTER SYSTEM RESET "+pgsql.QuoteIdent(st.Name)); err != nil {
		return fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return nil
}

// AlterSystemResetAll empties postgresql.auto.conf (ALTER SYSTEM RESET
// ALL): every value ALTER SYSTEM ever wrote, by anyone — often
// shared_preload_libraries and the like a packaging or an operator set
// there — goes at the next reload or restart. Only a superuser may.
func (s *Server) AlterSystemResetAll(ctx context.Context) error {
	const op = "alter system reset all"
	if err := refuseInTx(ctx, s, op); err != nil {
		return err
	}
	if _, err := s.exec(ctx, "ALTER SYSTEM RESET ALL"); err != nil {
		return fmt.Errorf("pgmo: %s: %w", op, err)
	}
	return nil
}

const reloadConfigurationStmt = `SELECT pg_catalog.pg_reload_conf()`

// ReloadConfiguration tells the server to read its configuration files
// again (pg_reload_conf, SIGHUP to the postmaster), which applies every
// changed parameter not of ContextPostmaster or ContextInternal and sets
// PendingRestart on a changed one of ContextPostmaster. It reports whether
// the signal was sent. The server reloads once the signal arrives, not
// necessarily when the call returns, and each session applies the new values
// when it next goes idle; a bad line is logged, and FileSettings shows it.
//
// Only a superuser may, unless EXECUTE on the function was granted
// (IsPermissionDenied otherwise). Under WithScript the statement is captured
// and it reports false.
func (s *Server) ReloadConfiguration(ctx context.Context) (bool, error) {
	return s.signalBackend(ctx, "reload the configuration", reloadConfigurationStmt)
}
