package pgmo_test

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/radix29/pgmo"
)

// testdata/server_log/audit.* are the records pgaudit 18.0 wrote for one
// session, in all three formats at once: every setting that changes a record,
// a statement over lines with commas and quotes, and object records.
func TestLogEntryAudit(t *testing.T) {
	read := func(f pgmo.LogFormat, ext string) []pgmo.AuditRecord {
		b, err := os.ReadFile("testdata/server_log/audit." + ext)
		if err != nil {
			t.Fatal(err)
		}
		var out []pgmo.AuditRecord
		for _, e := range parseAll(t, f, time.UTC, b) {
			a, ok := e.Audit()
			if !ok {
				t.Fatalf("%s: not a record: %q", ext, e.Message)
			}
			out = append(out, *a)
		}
		return out
	}
	got := read(pgmo.LogJSON, "json")
	if len(got) != 20 {
		t.Fatalf("%d records", len(got))
	}
	for i, want := range map[int]pgmo.AuditRecord{
		0: {Type: "SESSION", StatementID: 1, SubstatementID: 1, Class: "MISC", Command: "SET",
			Statement: "set pgaudit.log='all'", Parameters: "<not logged>"},
		4: {Type: "OBJECT", StatementID: 5, SubstatementID: 1, Class: "READ", Command: "SELECT", ObjectType: "TABLE",
			ObjectName: "public.t", Statement: "select a,\n\t'x,\"y\"' as \"q\"\nfrom t", Parameters: "<none>", Rows: 1, HasRows: true},
		7: {Type: "SESSION", StatementID: 7, SubstatementID: 1, Class: "WRITE", Command: "INSERT", ObjectType: "TABLE",
			ObjectName: "public.t", Statement: "prepare p(int,text) as insert into t(a) values ($1)",
			Parameters: `5,"a,""b"""`, Rows: 1, HasRows: true},
		10: {Type: "OBJECT", StatementID: 8, SubstatementID: 2, Class: "READ", Command: "SELECT", ObjectType: "TABLE",
			ObjectName: "public.t", Statement: "select a from t", Parameters: "<none>", Rows: 2, HasRows: true},
	} {
		if got[i] != want {
			t.Errorf("record %d:\n%+v\nwant\n%+v", i, got[i], want)
		}
	}
	for ext, f := range map[string]pgmo.LogFormat{"csv": pgmo.LogCSV, "log": pgmo.LogStderr} {
		if other := read(f, ext); !reflect.DeepEqual(other, got) {
			t.Errorf("%s differs from json:\n%+v\n%+v", ext, other, got)
		}
	}
}

func TestLogEntryAuditNot(t *testing.T) {
	for _, m := range []string{"", "checkpoint starting: time", "AUDIT: hello", "AUDIT: SESSION,1,1,READ,SELECT",
		`AUDIT: SESSION,1,1,READ,SELECT,,,"select 1`, "AUDIT: OTHER,1,1,READ,SELECT,,,select 1,<none>",
		"x AUDIT: SESSION,1,1,READ,SELECT,,,select 1,<none>"} {
		if a, ok := (&pgmo.LogEntry{Message: m}).Audit(); ok || a != nil {
			t.Errorf("%q is a record: %+v", m, a)
		}
	}
}
