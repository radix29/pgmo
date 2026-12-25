//go:build livedb

package pgmo

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/radix29/pgmo/pgsql"
)

// TestLiveClientEncoding reads and writes a LATIN1 database's names and values
// as UTF-8, on the pool and on a session, and a SQL_ASCII one's as they are
// stored, bytes that are no UTF-8 included.
func TestLiveClientEncoding(t *testing.T) {
	admin, ctx, cancel := liveDB(t)
	t.Cleanup(cancel) // after the databases are dropped
	stamp := time.Now().UnixNano()
	connect := func(encoding string) *Server {
		t.Helper()
		db := fmt.Sprintf("pgmo_live_enc_%s_%d", encoding, stamp)
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgsql.QuoteIdent(db)+" TEMPLATE template0 LC_COLLATE 'C' LC_CTYPE 'C' ENCODING "+
			pgsql.QuoteLiteral(encoding)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec(context.Background(), "DROP DATABASE "+pgsql.QuoteIdent(db)+" WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
		s, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, Database: db})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	const table = "tablé"
	storedBytes := func(s *Server, want int) {
		t.Helper()
		var n int
		if err := s.Pool().QueryRow(ctx, `SELECT pg_catalog.octet_length(v) FROM t`).Scan(&n); err != nil || n != want {
			t.Errorf("%s stores %d bytes (%v), want %d", s.CurrentDatabase(), n, err, want)
		}
	}

	latin := connect("LATIN1")
	if _, err := latin.Pool().Exec(ctx, `CREATE TABLE "`+table+`" (a integer)`); err != nil {
		t.Fatal(err)
	}
	if _, err := latin.DatabaseRef(latin.CurrentDatabase()).TableByName(ctx, "public", table); err != nil {
		t.Error(err)
	}
	sess, err := latin.OpenSession(ctx, latin.CurrentDatabase(), SessionHandlers{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	var name string
	if err := sess.QueryRow(ctx, `SELECT relname::pg_catalog.text FROM pg_catalog.pg_class WHERE relname = 'tablé'`).Scan(&name); err != nil || name != table {
		t.Errorf("a session reads %q (%v)", name, err)
	}

	ascii := connect("SQL_ASCII")
	if _, err := ascii.Pool().Exec(ctx, `CREATE TABLE t (v text); INSERT INTO t VALUES (E'caf\xe9')`); err != nil {
		t.Fatal(err)
	}
	storedBytes(ascii, 4)
	var v string
	if err := ascii.Pool().QueryRow(ctx, `SELECT v FROM t`).Scan(&v); err != nil || v != "caf\xe9" {
		t.Errorf("SQL_ASCII value read as %q (%v)", v, err)
	}
	if _, err := latin.Pool().Exec(ctx, `CREATE TABLE t (v text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := latin.Pool().Exec(ctx, `INSERT INTO t VALUES ($1)`, "café"); err != nil {
		t.Fatal(err)
	}
	storedBytes(latin, 4) // é is one byte in LATIN1, two in UTF-8
}
