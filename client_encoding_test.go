package pgmo

import (
	"context"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Every connection built from ConnectionOptions asks for UTF-8, unless the
// caller names an encoding; libpq's "auto" is no server value and counts as
// none, and the setting is matched in any case, never sent twice.
func TestClientEncoding(t *testing.T) {
	libpqFixture(t)
	for _, tc := range []struct {
		name string
		o    ConnectionOptions
		want map[string]string
	}{
		{"default", ConnectionOptions{Host: "h"}, map[string]string{"client_encoding": "UTF8"}},
		{"auto", ConnectionOptions{ConnString: "host=h client_encoding=auto"}, map[string]string{"client_encoding": "UTF8"}},
		{"connection string", ConnectionOptions{ConnString: "host=h client_encoding=LATIN1"}, map[string]string{"client_encoding": "LATIN1"}},
		{"params", ConnectionOptions{Host: "h", Params: map[string]string{"Client_Encoding": "WIN1252"}}, map[string]string{"Client_Encoding": "WIN1252"}},
	} {
		cfg, err := tc.o.poolConfig()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := maps.Clone(cfg.ConnConfig.RuntimeParams)
		delete(got, "application_name")
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: runtime parameters %v, want %v", tc.name, got, tc.want)
		}
	}
}

// UseUTF8 keeps the AfterConnect a caller's configuration already has.
func TestUseUTF8KeepsAfterConnect(t *testing.T) {
	called := false
	cfg := &pgconn.Config{AfterConnect: func(context.Context, *pgconn.PgConn) error { called = true; return nil }}
	UseUTF8(cfg)
	if err := cfg.AfterConnect(t.Context(), &pgconn.PgConn{}); err != nil || !called {
		t.Errorf("the configured AfterConnect ran: %v, %v", called, err)
	}
	if cfg.RuntimeParams["client_encoding"] != "UTF8" {
		t.Errorf("runtime parameters %v", cfg.RuntimeParams)
	}
}
