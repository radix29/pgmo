//go:build livedb

package gssapi

import (
	"flag"
	"testing"
	"time"

	"github.com/radix29/pgmo"
)

var liveDB = flag.String("livedb", "", "connection string of a server whose pg_hba.conf says gss")

// TestLiveSignIn signs in with the ticket kinit stored (KRB5CCNAME,
// KRB5_CONFIG).
func TestLiveSignIn(t *testing.T) {
	if *liveDB == "" {
		t.Skip("no -livedb")
	}
	Register()
	srv, err := pgmo.Connect(t.Context(), pgmo.ConnectionOptions{ConnString: *liveDB, ConnectTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	var gss bool
	var principal string
	if err := srv.Pool().QueryRow(t.Context(), `SELECT gss_authenticated, principal::pg_catalog.text
		FROM pg_catalog.pg_stat_gssapi WHERE pid = pg_catalog.pg_backend_pid()`).Scan(&gss, &principal); err != nil {
		t.Fatal(err)
	}
	if !gss || principal == "" {
		t.Errorf("gss %v, principal %q", gss, principal)
	}
}
