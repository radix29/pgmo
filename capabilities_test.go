package pgmo_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// capabilitiesRow is one answer to the capabilities read, in its SELECT
// order: role, the five attributes, the defined roles, the held roles, then
// the role names with their usage, admin and superuser answers (none here;
// see withRoles).
func capabilitiesRow(role string, super, createRole, createDB, repl, bypass bool, defined, held []string) []any {
	return []any{role, super, createRole, createDB, repl, bypass, defined, held, []string{}, []bool{}, []bool{}, []bool{}}
}

// withRoles is row with its role arrays replaced; no role is a superuser
// unless super names some.
func withRoles(row []any, names []string, usage, admin []bool, super ...bool) []any {
	out := slices.Clone(row)
	if super == nil {
		super = make([]bool, len(names))
	}
	out[8], out[9], out[10], out[11] = names, usage, admin, super
	return out
}

// Each role's name lands with its own usage and admin answers, a role not
// listed is unknown, and arrays of different lengths are refused rather than
// misread.
func TestCapabilitiesRoles(t *testing.T) {
	f := pgmotest.New(t)
	f.On("pg_has_role", pgmotest.Rows(withRoles(capabilitiesRow("app", false, true, false, false, false, []string{}, []string{}),
		[]string{"app", "grp", "managed", "other"},
		[]bool{true, true, false, false},
		[]bool{false, false, true, false},
		false, false, false, true)))
	c, err := f.Server().Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]pgmo.RoleAccess{
		"app": {Privileges: true}, "grp": {Privileges: true},
		"managed": {Admin: true}, "other": {Superuser: true},
	}
	if !maps.Equal(c.Roles, want) {
		t.Errorf("Roles = %v, want %v", c.Roles, want)
	}
	for name, a := range want {
		if held, known := c.HoldsPrivilegesOf(name); held != a.Privileges || !known {
			t.Errorf("HoldsPrivilegesOf(%q) = %v, %v", name, held, known)
		}
		if admin, known := c.AdminOf(name); admin != a.Admin || !known {
			t.Errorf("AdminOf(%q) = %v, %v", name, admin, known)
		}
		if super, known := c.IsSuperuserRole(name); super != a.Superuser || !known {
			t.Errorf("IsSuperuserRole(%q) = %v, %v", name, super, known)
		}
	}
	if super, known := c.IsSuperuserRole("new"); super || known {
		t.Errorf("IsSuperuserRole(new) = %v, %v; want unknown", super, known)
	}
	if held, known := c.HoldsPrivilegesOf("new"); held || known {
		t.Errorf("HoldsPrivilegesOf(new) = %v, %v; want unknown", held, known)
	}
	if admin, known := c.AdminOf("new"); admin || known {
		t.Errorf("AdminOf(new) = %v, %v; want unknown", admin, known)
	}

	for _, tc := range []struct{ usage, admin []bool }{
		{[]bool{true}, []bool{false, false}},
		{[]bool{true, true}, []bool{false}},
	} {
		f = pgmotest.New(t)
		f.On("pg_has_role", pgmotest.Rows(withRoles(capabilitiesRow("app", false, false, false, false, false, []string{}, []string{}),
			[]string{"a", "b"}, tc.usage, tc.admin)))
		if _, err := f.Server().Capabilities(t.Context()); err == nil {
			t.Errorf("misaligned role arrays (%d usage, %d admin): no error", len(tc.usage), len(tc.admin))
		}
	}
}

// Every field is filled from its own column, a defined role not held reads
// false, an undefined one has no key, and the probed names are sent as $1.
func TestCapabilitiesFillsEveryField(t *testing.T) {
	f := pgmotest.New(t)
	f.On("pg_has_role", pgmotest.Rows(capabilitiesRow("app", false, true, false, true, false,
		[]string{"pg_checkpoint", "pg_monitor", "pg_signal_backend"},
		[]string{"pg_monitor"})))
	s := f.Server()

	c, err := s.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := pgmo.Capabilities{
		Role: "app", CreateRole: true, Replication: true,
		PredefinedRoles: map[string]bool{"pg_checkpoint": false, "pg_monitor": true, "pg_signal_backend": false},
	}
	if c.Role != want.Role || c.Superuser || !c.CreateRole || c.CreateDB || !c.Replication || c.BypassRLS {
		t.Errorf("attributes = %+v, want %+v", *c, want)
	}
	if len(c.PredefinedRoles) != len(want.PredefinedRoles) {
		t.Errorf("PredefinedRoles = %v, want %v", c.PredefinedRoles, want.PredefinedRoles)
	}
	for k, v := range want.PredefinedRoles {
		if got, ok := c.PredefinedRoles[k]; !ok || got != v {
			t.Errorf("PredefinedRoles[%q] = %v, %v; want %v", k, got, ok, v)
		}
	}
	if !c.Probed() || !c.InRole("pg_monitor") || c.InRole("pg_signal_backend") || c.InRole("pg_maintain") {
		t.Errorf("Probed/InRole wrong for %v", c.PredefinedRoles)
	}
	if !c.Defines("pg_checkpoint") || c.Defines("pg_maintain") {
		t.Errorf("Defines wrong for %v", c.PredefinedRoles)
	}

	var sentArg any
	for _, q := range f.Queries() {
		if strings.Contains(q.Text, "pg_has_role") {
			sentArg = q.Arg(0)
		}
	}
	if got, ok := sentArg.([]string); !ok || !slices.Equal(got, pgmo.ProbedPredefinedRoles) {
		t.Errorf("$1 = %#v, want ProbedPredefinedRoles", sentArg)
	}
}

// Each attribute column lands in its own field: a row with one attribute
// true at a time sets that one alone.
func TestCapabilitiesAttributeColumns(t *testing.T) {
	get := []func(*pgmo.Capabilities) bool{
		func(c *pgmo.Capabilities) bool { return c.Superuser },
		func(c *pgmo.Capabilities) bool { return c.CreateRole },
		func(c *pgmo.Capabilities) bool { return c.CreateDB },
		func(c *pgmo.Capabilities) bool { return c.Replication },
		func(c *pgmo.Capabilities) bool { return c.BypassRLS },
	}
	for i := range get {
		attrs := make([]bool, len(get))
		attrs[i] = true
		f := pgmotest.New(t)
		f.On("pg_has_role", pgmotest.Rows(capabilitiesRow("r", attrs[0], attrs[1], attrs[2], attrs[3], attrs[4], []string{}, []string{})))
		c, err := f.Server().Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for j, g := range get {
			if g(c) != (i == j) {
				t.Errorf("column %d true: field %d = %v", i+1, j, g(c))
			}
		}
		if c.IsSuperuser() != (i == 0) {
			t.Errorf("column %d true: IsSuperuser = %v", i+1, c.IsSuperuser())
		}
		if !c.Probed() {
			t.Error("no predefined role defined: Probed = false, want true")
		}
	}
}

// A nil or zero Capabilities knows nothing: not probed, no role, no
// attribute — and no panic.
func TestCapabilitiesNilSafe(t *testing.T) {
	for _, c := range []*pgmo.Capabilities{nil, {}} {
		if c.Probed() || c.IsSuperuser() || c.InRole("pg_monitor") || c.Defines("pg_monitor") {
			t.Errorf("%#v answers as probed", c)
		}
		if _, known := c.HoldsPrivilegesOf("r"); known {
			t.Errorf("%#v: HoldsPrivilegesOf known", c)
		}
		if _, known := c.AdminOf("r"); known {
			t.Errorf("%#v: AdminOf known", c)
		}
	}
}

// A failed read is reported once, prefixed, with the server's error kept.
func TestCapabilitiesReadFails(t *testing.T) {
	f := pgmotest.New(t)
	f.On("pg_has_role", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied"}))
	_, err := f.Server().Capabilities(t.Context())
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42501" || !strings.HasPrefix(err.Error(), "pgmo: read capabilities: ") {
		t.Errorf("err = %v, want the 42501 prefixed once", err)
	}
	if n := strings.Count(err.Error(), "pgmo:"); n != 1 {
		t.Errorf("err = %v: %d prefixes", err, n)
	}
}

// Inside InTransaction the read runs on the transaction, where SET LOCAL
// ROLE changes current_user.
func TestCapabilitiesJoinsTheTransaction(t *testing.T) {
	f := pgmotest.New(t)
	f.On("pg_has_role", pgmotest.Rows(capabilitiesRow("r", false, false, false, false, false, []string{}, []string{})))
	s := f.Server()
	err := s.InTransaction(t.Context(), func(ctx context.Context) error {
		_, err := s.Capabilities(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range f.Queries() {
		if strings.Contains(q.Text, "pg_has_role") && q.Tx != 1 {
			t.Errorf("read ran in transaction %d, want 1", q.Tx)
		}
	}
}

// No row (current_user is a role dropped since the session began) is
// pgx.ErrNoRows, not a zero Capabilities that reads as probed.
func TestCapabilitiesNoRow(t *testing.T) {
	f := pgmotest.New(t)
	f.On("pg_has_role", pgmotest.Rows())
	c, err := f.Server().Capabilities(t.Context())
	if !errors.Is(err, pgx.ErrNoRows) || c != nil {
		t.Errorf("Capabilities = %v, %v; want nil, ErrNoRows", c, err)
	}
}

// databasePrivilegesRow is one database's answer, in its SELECT order: name,
// CREATE, CONNECT, TEMPORARY, datallowconn, invalid.
func databasePrivilegesRow(name string, create, connect, temp, allow, invalid bool) []any {
	return []any{name, create, connect, temp, allow, invalid}
}

// Each column lands in its own field, a database per row, keyed by name.
func TestDatabasePrivilegesColumns(t *testing.T) {
	f := pgmotest.New(t)
	f.On("has_database_privilege", pgmotest.Rows(
		databasePrivilegesRow("c", true, false, false, false, false),
		databasePrivilegesRow("n", false, true, false, false, false),
		databasePrivilegesRow("t", false, false, true, false, false),
		databasePrivilegesRow("a", false, false, false, true, false),
		databasePrivilegesRow("i", false, false, false, false, true),
	))
	got, err := f.Server().DatabasePrivileges(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]pgmo.DatabasePrivileges{
		"c": {Create: true},
		"n": {Connect: true},
		"t": {Temporary: true},
		"a": {AllowConnections: true},
		"i": {Invalid: true},
	}
	if !maps.Equal(got, want) {
		t.Errorf("DatabasePrivileges = %+v, want %+v", got, want)
	}
}

// CanConnect needs CONNECT and a database that takes connections.
func TestDatabasePrivilegesCanConnect(t *testing.T) {
	for _, tc := range []struct {
		p    pgmo.DatabasePrivileges
		want bool
	}{
		{pgmo.DatabasePrivileges{Connect: true, AllowConnections: true}, true},
		{pgmo.DatabasePrivileges{Connect: false, AllowConnections: true}, false},
		{pgmo.DatabasePrivileges{Connect: true, AllowConnections: false}, false},
		{pgmo.DatabasePrivileges{Connect: true, AllowConnections: true, Invalid: true}, false},
	} {
		if got := tc.p.CanConnect(); got != tc.want {
			t.Errorf("%+v.CanConnect() = %v, want %v", tc.p, got, tc.want)
		}
	}
}

// No database visible is an empty map, not nil and not an error.
func TestDatabasePrivilegesEmpty(t *testing.T) {
	f := pgmotest.New(t)
	f.On("has_database_privilege", pgmotest.Rows())
	got, err := f.Server().DatabasePrivileges(t.Context())
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("DatabasePrivileges = %#v, %v; want an empty map", got, err)
	}
}

// A failed read is reported once, prefixed, with the server's error kept.
func TestDatabasePrivilegesReadFails(t *testing.T) {
	f := pgmotest.New(t)
	f.On("has_database_privilege", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "permission denied"}))
	_, err := f.Server().DatabasePrivileges(t.Context())
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42501" || !strings.HasPrefix(err.Error(), "pgmo: read database privileges: ") {
		t.Errorf("err = %v, want the 42501 prefixed once", err)
	}
	if n := strings.Count(err.Error(), "pgmo:"); n != 1 {
		t.Errorf("err = %v: %d prefixes", err, n)
	}
}

// Inside InTransaction the read runs on the transaction, where SET LOCAL
// ROLE changes current_user.
func TestDatabasePrivilegesJoinsTheTransaction(t *testing.T) {
	f := pgmotest.New(t)
	f.On("has_database_privilege", pgmotest.Rows())
	s := f.Server()
	err := s.InTransaction(t.Context(), func(ctx context.Context) error {
		_, err := s.DatabasePrivileges(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, q := range f.Queries() {
		if strings.Contains(q.Text, "has_database_privilege") {
			n++
			if q.Tx != 1 {
				t.Errorf("read ran in transaction %d, want 1", q.Tx)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
}
