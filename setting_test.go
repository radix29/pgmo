package pgmo_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// The column types of the settings read, in SELECT order, as the server
// sends them.
var settingTypes = []uint32{pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
	pgtype.TextArrayOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.Int4OID, pgtype.BoolOID, pgtype.BoolOID}

// settingMatch tells the settings read apart in a fake.
const settingMatch = "FROM pg_catalog.pg_settings s\n"

// Two settings with every column set to something its neighbour's is not.
var (
	rowSetting1 = []any{"DateStyle", "ISO, MDY", "", "Client Connection Defaults / Locale and Formatting",
		"Sets the display format for date and time values.", "Also controls interpretation of ambiguous date inputs.",
		"user", "string", "configuration file", "", "", []string{}, "ISO, MDY", "ISO, MDY",
		"/etc/postgresql/18/main/postgresql.conf", int32(781), false, true}
	rowSetting2 = []any{"wal_level", "logical", "", "Write-Ahead Log / Settings", "Sets the level of information written to the WAL.", "",
		"postmaster", "enum", "default", "", "", []string{"minimal", "replica", "logical"}, "replica", "logical",
		"", int32(0), true, false}
)

// The rows above as Settings, without their Server.
var wantSettings = []pgmo.Setting{
	{Name: "DateStyle", Value: "ISO, MDY", Category: "Client Connection Defaults / Locale and Formatting",
		Description: "Sets the display format for date and time values.", ExtraDescription: "Also controls interpretation of ambiguous date inputs.",
		Context: pgmo.ContextUser, Type: pgmo.SettingString, Source: "configuration file", EnumValues: []string{},
		BootValue: "ISO, MDY", ResetValue: "ISO, MDY", SourceFile: "/etc/postgresql/18/main/postgresql.conf", SourceLine: 781,
		CanAlterSystem: true},
	{Name: "wal_level", Value: "logical", Category: "Write-Ahead Log / Settings", Description: "Sets the level of information written to the WAL.",
		Context: pgmo.ContextPostmaster, Type: pgmo.SettingEnum, Source: "default", EnumValues: []string{"minimal", "replica", "logical"},
		BootValue: "replica", ResetValue: "logical", PendingRestart: true},
}

func checkSettings(t *testing.T, got []*pgmo.Setting, s *pgmo.Server) {
	t.Helper()
	for i, st := range got {
		if st.Server() != s {
			t.Errorf("[%d].Server() = %v, want %v", i, st.Server(), s)
		}
		g := *st
		g.SetServer(nil)
		if !reflect.DeepEqual(g, wantSettings[i]) {
			t.Errorf("[%d] =\n%+v\nwant\n%+v", i, g, wantSettings[i])
		}
	}
	if n := reflect.TypeFor[pgmo.Setting]().NumField(); n != 19 {
		t.Errorf("Setting has %d fields; this test checks 19 — add the new one", n)
	}
}

// The listing fills every field, pushes a name criterion into the query
// against the name folded as the server folds one, drops the criteria a
// parameter has no column for, and orders by name.
func TestSettingsFiltered(t *testing.T) {
	yes := true
	f := pgmotest.New(t)
	f.On(settingMatch, rowsOf(settingTypes, rowSetting1, rowSetting2))
	s := f.Server()
	got, err := s.Settings(t.Context(), pgmo.ObjectFilter{
		Name:            []pgmo.TextCriterion{{Op: pgmo.TextContains, Value: "DATE"}},
		Schema:          []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: "app"}},
		System:          &yes,
		ExtensionMember: &yes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d settings, want 2", len(got))
	}
	checkSettings(t, got, s)
	last := lastQuery(f)
	for _, w := range []string{
		"pg_catalog.has_parameter_privilege(s.name, 'ALTER SYSTEM')",
		"COALESCE(s.enumvals, '{}'::pg_catalog.text[])",
		"COALESCE(s.pending_restart, false)",
	} {
		if !strings.Contains(last.Text, w) {
			t.Errorf("no %q in\n%s", w, last.Text)
		}
	}
	if !strings.HasSuffix(last.Text, `WHERE true AND pg_catalog.strpos(pg_catalog.lower(s.name::pg_catalog.text COLLATE "C"), $1) > 0`+"\n"+`ORDER BY s.name COLLATE "C"`) ||
		len(last.Args) != 1 || last.Arg(0) != "date" {
		t.Errorf("filter not pushed down, then ordered: args %v\n%s", last.Args, last.Text)
	}
}

// SettingByName folds A–Z alone, as the server compares a parameter's name,
// binds it as $1, and tells a missing parameter apart; the Ref reads
// nothing.
func TestSettingByName(t *testing.T) {
	f := pgmotest.New(t)
	f.On(settingMatch, rowsOf(settingTypes, rowSetting1))
	s := f.Server()
	st, err := s.SettingByName(t.Context(), "dateStyle")
	if err != nil {
		t.Fatal(err)
	}
	checkSettings(t, []*pgmo.Setting{st}, s)
	last := lastQuery(f)
	if !strings.HasSuffix(last.Text, `AND pg_catalog.lower(s.name::pg_catalog.text COLLATE "C") = $1::pg_catalog.text`) || last.Arg(0) != "datestyle" {
		t.Errorf("name not folded and bound as $1: args %v\n%s", last.Args, last.Text)
	}
	if _, err := s.SettingByName(t.Context(), "ÄB_C"); err != nil {
		t.Fatal(err)
	}
	if got := lastQuery(f).Arg(0); got != "Äb_c" {
		t.Errorf("folded %q, want only ASCII lowered", got)
	}

	f = pgmotest.New(t)
	f.On(settingMatch, rowsOf(settingTypes))
	s = f.Server()
	if _, err := s.SettingByName(t.Context(), "no_such"); !errors.Is(err, pgmo.ErrNotFound) ||
		!strings.Contains(err.Error(), `setting no_such not found`) {
		t.Errorf("missing: err = %v, want ErrNotFound naming it", err)
	}
	n := len(f.Queries())
	if r := s.SettingRef("work_mem"); r.Name != "work_mem" || r.Server() != s || len(f.Queries()) != n {
		t.Errorf("SettingRef = %+v, sent %d", r, len(f.Queries())-n)
	}
}

// Values splits a list-quoted parameter as AlterSystemSet takes it back.
func TestSettingValues(t *testing.T) {
	st := pgmo.Setting{Name: "search_path", Value: `"$user", public`}
	if got := st.Values(); !reflect.DeepEqual(got, []string{"$user", "public"}) {
		t.Errorf("search_path Values() = %q", got)
	}
	st = pgmo.Setting{Name: "DateStyle", Value: "ISO, MDY"}
	if got := st.Values(); !reflect.DeepEqual(got, []string{"ISO, MDY"}) {
		t.Errorf("DateStyle Values() = %q", got)
	}
}

// FileSettings reads pg_file_settings in the server's order, every column.
func TestFileSettings(t *testing.T) {
	f := pgmotest.New(t)
	f.On("FROM pg_catalog.pg_file_settings f\n", rowsOf([]uint32{pgtype.TextOID, pgtype.Int4OID, pgtype.Int4OID,
		pgtype.TextOID, pgtype.TextOID, pgtype.BoolOID, pgtype.TextOID},
		[]any{"/etc/postgresql.conf", int32(64), int32(1), "port", "5418", true, ""},
		[]any{"/data/postgresql.auto.conf", int32(4), int32(2), "max_prepared_transactions", "1", false, "setting could not be applied"},
	))
	got, err := f.Server().FileSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []pgmo.FileSetting{
		{SourceFile: "/etc/postgresql.conf", SourceLine: 64, SeqNo: 1, Name: "port", Value: "5418", Applied: true},
		{SourceFile: "/data/postgresql.auto.conf", SourceLine: 4, SeqNo: 2, Name: "max_prepared_transactions", Value: "1",
			Error: "setting could not be applied"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("= %+v\nwant %+v", got, want)
	}
	if last := lastQuery(f); !strings.HasSuffix(last.Text, "ORDER BY f.seqno") {
		t.Errorf("not in the server's order:\n%s", last.Text)
	}
}

func TestSettingAllowedValues(t *testing.T) {
	for _, c := range []struct {
		st   pgmo.Setting
		want string
	}{
		{pgmo.Setting{Type: pgmo.SettingBool}, "on, off"},
		{pgmo.Setting{Type: pgmo.SettingEnum, EnumValues: []string{"minimal", "replica", "logical"}}, "minimal, replica, logical"},
		{pgmo.Setting{Type: pgmo.SettingInteger, Min: "16", Max: "1073741823", Unit: "8kB"}, "16 to 1073741823 (8kB)"},
		{pgmo.Setting{Type: pgmo.SettingReal, Min: "0", Max: "1"}, "0 to 1"},
		{pgmo.Setting{Type: pgmo.SettingString}, ""},
	} {
		if got := c.st.AllowedValues(); got != c.want {
			t.Errorf("%s: AllowedValues = %q, want %q", c.st.Type, got, c.want)
		}
	}
}
