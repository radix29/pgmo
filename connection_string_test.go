package pgmo

import (
	"errors"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestParseConnectionStringFields holds each form to the fields, Params and
// leftover ConnString it parses into.
func TestParseConnectionStringFields(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want ConnectionOptions
	}{
		{"", ConnectionOptions{}},
		{"host=db1 port=5433 dbname=app user=alice password=s3cret",
			ConnectionOptions{Host: "db1", Port: 5433, Database: "app", User: "alice", Password: "s3cret"}},
		{"host='db 1' user='o\\'brien' password=a\\ b",
			ConnectionOptions{Host: "db 1", User: "o'brien", Password: "a b"}},
		{"service=pg18 sslmode=verify-full sslrootcert=/etc/ca.pem application_name=x connect_timeout=7 target_session_attrs=read-write",
			ConnectionOptions{Service: "pg18", SSLMode: SSLModeVerifyFull, SSLRootCert: "/etc/ca.pem",
				ApplicationName: "x", ConnectTimeout: 7 * time.Second, TargetSessionAttrs: TargetSessionReadWrite}},
		{"host=db1 search_path=app,public statement_timeout=5s",
			ConnectionOptions{Host: "db1", Params: map[string]string{"search_path": "app,public", "statement_timeout": "5s"}}},
		{"host=db1 channel_binding=require passfile=/tmp/pass",
			ConnectionOptions{Host: "db1", ConnString: "channel_binding=require passfile=/tmp/pass"}},
		{"postgres://alice:p%40ss@db1:5433/app?sslmode=require&search_path=app",
			ConnectionOptions{Host: "db1", Port: 5433, Database: "app", User: "alice", Password: "p@ss",
				SSLMode: SSLModeRequire, Params: map[string]string{"search_path": "app"}}},
		{"postgresql://db1,db2/app", ConnectionOptions{Host: "db1,db2", Database: "app"}},
		{"postgresql://db1:5433,db2:5433/app", ConnectionOptions{Host: "db1,db2", Port: 5433, Database: "app"}},
		{"postgresql://db1:5432,db2:5433/app", ConnectionOptions{Database: "app", ConnString: "host=db1,db2 port=5432,5433"}},
		{"postgres://[::1]:5432/app?ssl=true", ConnectionOptions{Host: "::1", Port: 5432, Database: "app", SSLMode: SSLModeRequire}},
		{"postgres:///app?host=/var/run/postgresql", ConnectionOptions{Host: "/var/run/postgresql", Database: "app"}},
	} {
		got, err := ParseConnectionString(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tc.in, got, tc.want)
		}
	}
}

// TestParseConnectionStringRefusals holds malformed text, and options
// Connect would refuse, to ErrInvalidRequest — without the password in the
// message.
func TestParseConnectionStringRefusals(t *testing.T) {
	for _, in := range []string{
		"host",
		"host=db1 password='s3cret",
		"ho st=db1",
		"port=99999",
		"port=abc",
		"sslmode=sometimes",
		"connect_timeout=soon",
		"sslcert=/a.crt",
		"postgres://alice:s3cret%zz@db1/app",
		"postgres://db1/app?a=b=c",
		"host=db1\x00",
	} {
		_, err := ParseConnectionString(in)
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%q: err = %v, want ErrInvalidRequest", in, err)
			continue
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%q: the error quotes the password: %v", in, err)
		}
	}
}

// TestConnectionStringWrites holds ConnectionString to its order, minimal
// quoting, masking, and the fields winning over ConnString.
func TestConnectionStringWrites(t *testing.T) {
	o := ConnectionOptions{
		Host: "db1", Port: 5433, Database: "my app", User: "alice", Password: "s3cret",
		SSLMode:    SSLModeRequire,
		Params:     map[string]string{"search_path": "app"},
		ConnString: "postgres://bob:old@other/olddb?channel_binding=require",
	}
	got, err := o.ConnectionString(true)
	if err != nil {
		t.Fatal(err)
	}
	want := "host=db1 port=5433 dbname='my app' user=alice password=******** sslmode=require channel_binding=require search_path=app"
	if got != want {
		t.Errorf("masked:\n got %s\nwant %s", got, want)
	}
	if got, _ := o.ConnectionString(false); !strings.Contains(got, "password=s3cret") {
		t.Errorf("unmasked: %s", got)
	}
	// A password only ConnString carries is masked too.
	o2 := ConnectionOptions{ConnString: "host=db1 password=s3cret"}
	if got, _ := o2.ConnectionString(true); strings.Contains(got, "s3cret") {
		t.Errorf("ConnString's password leaked: %s", got)
	}
	if _, err := (ConnectionOptions{Port: -1}).ConnectionString(true); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad port: %v", err)
	}
}

// TestConnectionStringAgreesWithPgx is the fidelity oracle: for each string,
// pgx's own ParseConfig of it, of ParseConnectionString's options resolved
// as Connect resolves them, and of ConnectionString's text all give the same
// connection — host list, port, database, user, password, TLS mode and
// runtime parameters. The libpq environment is cleared, so nothing but the
// text decides.
func TestConnectionStringAgreesWithPgx(t *testing.T) {
	clearLibpqEnv(t)
	for _, s := range []string{
		"host=db1 port=5433 dbname=app user=alice password=s3cret",
		"host='db 1' user='o\\'brien' password='it\\'s' dbname=a\\ b",
		"host=db1 user=alice sslmode=disable search_path='app, public' statement_timeout=5s",
		"host=db1,db2 port=5432,5433 user=alice sslmode=disable",
		"postgres://alice:p%40ss@db1:5433/app?sslmode=disable&search_path=app",
		"postgresql://alice@db1:5433,db2:5433/app?sslmode=disable",
		"postgresql://alice@db1,db2:5433/app?sslmode=disable",
		"postgres://alice@[::1]:5432/app?ssl=true",
		"postgres://alice@db1/app?sslmode=disable&channel_binding=disable",
	} {
		want, err := pgconn.ParseConfig(s)
		if err != nil {
			t.Fatalf("pgx refuses %q: %v", s, err)
		}
		o, err := ParseConnectionString(s)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		cs, err := o.connString()
		if err != nil {
			t.Errorf("%q: connString: %v", s, err)
			continue
		}
		viaFields, err := pgconn.ParseConfig(cs)
		if err != nil {
			t.Errorf("%q: pgx refuses the fields' %q: %v", s, cs, err)
			continue
		}
		if o.Password != "" {
			viaFields.Password = o.Password
		}
		text, err := o.ConnectionString(false)
		if err != nil {
			t.Errorf("%q: ConnectionString: %v", s, err)
			continue
		}
		viaText, err := pgconn.ParseConfig(text)
		if err != nil {
			t.Errorf("%q: pgx refuses ConnectionString's %q: %v", s, text, err)
			continue
		}
		for name, got := range map[string]*pgconn.Config{"fields": viaFields, "ConnectionString": viaText} {
			if d := configDiff(want, got); d != "" {
				t.Errorf("%q via %s: %s", s, name, d)
			}
		}
	}
}

// configDiff names the first connection setting where a and b differ.
func configDiff(a, b *pgconn.Config) string {
	hosts := func(c *pgconn.Config) []string {
		out := []string{c.Host + ":" + strconv.Itoa(int(c.Port))}
		for _, f := range c.Fallbacks {
			tls := f.TLSConfig != nil
			out = append(out, f.Host+":"+strconv.Itoa(int(f.Port))+map[bool]string{true: "+tls", false: ""}[tls])
		}
		return out
	}
	switch {
	case !reflect.DeepEqual(hosts(a), hosts(b)):
		return "hosts " + strings.Join(hosts(a), ",") + " vs " + strings.Join(hosts(b), ",")
	case a.Database != b.Database:
		return "database " + a.Database + " vs " + b.Database
	case a.User != b.User:
		return "user " + a.User + " vs " + b.User
	case a.Password != b.Password:
		return "the passwords differ"
	case (a.TLSConfig == nil) != (b.TLSConfig == nil):
		return "TLS differs"
	case !maps.Equal(a.RuntimeParams, b.RuntimeParams):
		return "runtime params differ"
	}
	return ""
}
