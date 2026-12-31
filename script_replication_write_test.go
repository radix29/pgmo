package pgmo_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

// The statements of logical replication's writes (P16.3), whole, through
// quote-hostile names, each captured as run in the object's own database.
func TestScriptReplicationWrites(t *testing.T) {
	f := pgmotest.New(t)
	f.Version = pgmo.PostgreSQL19
	d := f.Server().DatabaseRef(hostileDB)
	p, s := d.PublicationRef(`P"b`), d.SubscriptionRef(`S"b`)
	type call = func(ctx context.Context) error
	pub := func(req pgmo.CreatePublicationRequest) call {
		return func(ctx context.Context) error { _, err := d.CreatePublication(ctx, req); return err }
	}
	sub := func(req pgmo.CreateSubscriptionRequest) call {
		return func(ctx context.Context) error { _, err := d.CreateSubscription(ctx, req); return err }
	}
	tables := []*pgmo.PublicationTable{{Schema: `My "S"`, Name: "user", Columns: []string{"a", `b"c`}, RowFilter: "a > 0"}, {Schema: "app", Name: "t"}}
	members := pgmo.PublicationMembers{Tables: tables, Schemas: []string{"user"}}
	const list = `TABLE ONLY "My ""S"""."user" (a, "b""c") WHERE (a > 0), TABLE ONLY app.t, TABLES IN SCHEMA "user"`

	runScriptCasesIn(t, f, hostileDB, []scriptCase{
		{"publication of nothing", pub(pgmo.CreatePublicationRequest{Name: `P"b`}), `CREATE PUBLICATION "P""b"`},
		{"publication, members and options", pub(pgmo.CreatePublicationRequest{Name: "p", Members: members, Options: pgmo.PublicationOptions{
			Operations: &pgmo.PublicationOperations{Insert: true, Delete: true}, ViaRoot: new(false), GeneratedColumns: new("stored")}}),
			`CREATE PUBLICATION p FOR ` + list + ` WITH (publish = 'insert, delete', publish_via_partition_root = false, publish_generated_columns = 'stored')`},
		{"publication, everything but", pub(pgmo.CreatePublicationRequest{Name: "p", Members: pgmo.PublicationMembers{AllTables: true, AllSequences: true, Except: tables[1:]}}),
			`CREATE PUBLICATION p FOR ALL TABLES EXCEPT (TABLE ONLY app.t), ALL SEQUENCES`},
		{"publication options", func(ctx context.Context) error {
			return p.Alter(ctx, pgmo.PublicationOptions{Operations: &pgmo.PublicationOperations{}, ViaRoot: new(true)})
		}, `ALTER PUBLICATION "P""b" SET (publish = '', publish_via_partition_root = true)`},
		{"publication set", func(ctx context.Context) error { return p.SetMembers(ctx, members) }, `ALTER PUBLICATION "P""b" SET ` + list},
		{"publication set all", func(ctx context.Context) error {
			return p.SetMembers(ctx, pgmo.PublicationMembers{AllSequences: true})
		}, `ALTER PUBLICATION "P""b" SET ALL SEQUENCES`},
		{"publication add", func(ctx context.Context) error { return p.AddMembers(ctx, members) }, `ALTER PUBLICATION "P""b" ADD ` + list},
		{"publication drop members", func(ctx context.Context) error { return p.DropMembers(ctx, members) },
			`ALTER PUBLICATION "P""b" DROP TABLE ONLY "My ""S"""."user", TABLE ONLY app.t, TABLES IN SCHEMA "user"`},
		{"publication owner", func(ctx context.Context) error { return p.SetOwner(ctx, "user") }, `ALTER PUBLICATION "P""b" OWNER TO "user"`},
		{"publication rename", func(ctx context.Context) error { return p.Rename(ctx, "user") }, `ALTER PUBLICATION "P""b" RENAME TO "user"`},
		{"publication comment", func(ctx context.Context) error { return p.SetComment(ctx, "o'b") }, `COMMENT ON PUBLICATION "P""b" IS 'o''b'`},
		{"publication drop", func(ctx context.Context) error { return p.Drop(ctx, pgmo.DropOptions{Cascade: true}) }, `DROP PUBLICATION "P""b" CASCADE`},

		{"subscription", sub(pgmo.CreateSubscriptionRequest{Name: `S"b`, ConnInfo: "host=h  dbname=d", Publications: []string{"p", `Q"q`}}),
			`CREATE SUBSCRIPTION "S""b" CONNECTION 'host=h  dbname=d' PUBLICATION p, "Q""q"`},
		{"subscription, every option", sub(pgmo.CreateSubscriptionRequest{Name: "s", ConnInfo: "host=h", Publications: []string{"p"},
			Connect: new(true), Enabled: new(false), CreateSlot: new(false), CopyData: new(false),
			Options: pgmo.SubscriptionOptions{SlotName: new("sl"), SynchronousCommit: new("local"), Binary: new(true), Streaming: new("parallel"),
				TwoPhase: new(true), DisableOnError: new(true), PasswordRequired: new(false), RunAsOwner: new(true), OriginFilter: new("none"),
				Failover: new(true), RetainDeadTuples: new(true), MaxRetention: new(1500 * time.Millisecond), WALReceiverTimeout: new("5s")}}),
			`CREATE SUBSCRIPTION s CONNECTION 'host=h' PUBLICATION p WITH (connect = true, enabled = false, create_slot = false, copy_data = false, ` +
				`slot_name = 'sl', synchronous_commit = 'local', binary = true, streaming = 'parallel', two_phase = true, disable_on_error = true, ` +
				`password_required = false, run_as_owner = true, origin = 'none', failover = true, retain_dead_tuples = true, ` +
				`max_retention_duration = 1500, wal_receiver_timeout = '5s')`},
		{"subscription through a server", sub(pgmo.CreateSubscriptionRequest{Name: "s", ForeignServer: `F"s`, Publications: []string{"p"}}),
			`CREATE SUBSCRIPTION s SERVER "F""s" PUBLICATION p`},
		{"subscription options", func(ctx context.Context) error {
			return s.Alter(ctx, pgmo.SubscriptionOptions{SlotName: new(""), TwoPhase: new(false)})
		}, `ALTER SUBSCRIPTION "S""b" SET (slot_name = NONE, two_phase = false)`},
		{"subscription enable", s.Enable, `ALTER SUBSCRIPTION "S""b" ENABLE`},
		{"subscription disable", s.Disable, `ALTER SUBSCRIPTION "S""b" DISABLE`},
		{"subscription connection", func(ctx context.Context) error { return s.SetConnection(ctx, "host=o'b", "") }, `ALTER SUBSCRIPTION "S""b" CONNECTION 'host=o''b'`},
		{"subscription publications", func(ctx context.Context) error {
			return s.SetPublications(ctx, []string{"p", "user"}, pgmo.SubscriptionRefresh{})
		}, `ALTER SUBSCRIPTION "S""b" SET PUBLICATION p, "user"`},
		{"subscription publications, no refresh", func(ctx context.Context) error {
			return s.SetPublications(ctx, []string{"p"}, pgmo.SubscriptionRefresh{Skip: true, NoCopy: true})
		}, `ALTER SUBSCRIPTION "S""b" SET PUBLICATION p WITH (refresh = false)`},
		{"subscription publications, no copy", func(ctx context.Context) error {
			return s.SetPublications(ctx, []string{"p"}, pgmo.SubscriptionRefresh{NoCopy: true})
		}, `ALTER SUBSCRIPTION "S""b" SET PUBLICATION p WITH (copy_data = false)`},
		{"subscription refresh", func(ctx context.Context) error { return s.RefreshPublication(ctx, pgmo.SubscriptionRefresh{}) },
			`ALTER SUBSCRIPTION "S""b" REFRESH PUBLICATION`},
		{"subscription refresh, no copy", func(ctx context.Context) error {
			return s.RefreshPublication(ctx, pgmo.SubscriptionRefresh{NoCopy: true})
		}, `ALTER SUBSCRIPTION "S""b" REFRESH PUBLICATION WITH (copy_data = false)`},
		{"subscription sequences", s.RefreshSequences, `ALTER SUBSCRIPTION "S""b" REFRESH SEQUENCES`},
		{"subscription skip", func(ctx context.Context) error { return s.Skip(ctx, 0x1_0000_00AB) }, `ALTER SUBSCRIPTION "S""b" SKIP (lsn = '1/AB')`},
		{"subscription skip none", func(ctx context.Context) error { return s.Skip(ctx, 0) }, `ALTER SUBSCRIPTION "S""b" SKIP (lsn = NONE)`},
		{"subscription owner", func(ctx context.Context) error { return s.SetOwner(ctx, "user") }, `ALTER SUBSCRIPTION "S""b" OWNER TO "user"`},
		{"subscription rename", func(ctx context.Context) error { return s.Rename(ctx, "user") }, `ALTER SUBSCRIPTION "S""b" RENAME TO "user"`},
		{"subscription comment", func(ctx context.Context) error { return s.SetComment(ctx, "") }, `COMMENT ON SUBSCRIPTION "S""b" IS NULL`},
		{"subscription drop", func(ctx context.Context) error { return s.Drop(ctx, pgmo.DropSubscriptionOptions{}) }, `DROP SUBSCRIPTION "S""b"`},
	})

	ctx, script := pgmo.WithScript(t.Context())
	if err := errors.Join(s.Drop(ctx, pgmo.DropSubscriptionOptions{KeepSlot: true}), f.Server().DropReplicationSlot(ctx, "o'b")); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range script.Entries() {
		got = append(got, e.SQL)
	}
	want := []string{`ALTER SUBSCRIPTION "S""b" DISABLE`, `ALTER SUBSCRIPTION "S""b" SET (slot_name = NONE)`, `DROP SUBSCRIPTION "S""b"`,
		`SELECT pg_catalog.pg_drop_replication_slot('o''b')`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("a drop keeping the slot, and the slot's:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReplicationWritesRefuse(t *testing.T) {
	f := pgmotest.New(t)
	f.Version = pgmo.PostgreSQL15
	d := f.Server().DatabaseRef("app")
	p, s := d.PublicationRef("p"), d.SubscriptionRef("s")
	inv, ver := pgmo.ErrInvalidRequest, pgmo.ErrUnsupportedVersion
	type pm = pgmo.PublicationMembers
	type cs = pgmo.CreateSubscriptionRequest
	type so = pgmo.SubscriptionOptions
	pub := func(name string, m pm, o pgmo.PublicationOptions) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := d.CreatePublication(ctx, pgmo.CreatePublicationRequest{Name: name, Members: m, Options: o})
			return err
		}
	}
	sub := func(r cs) func(context.Context) error {
		return func(ctx context.Context) error { _, err := d.CreateSubscription(ctx, r); return err }
	}
	alter := func(o so) func(context.Context) error {
		return func(ctx context.Context) error { return s.Alter(ctx, o) }
	}
	one := []string{"p"}
	tb := []*pgmo.PublicationTable{{Schema: "a", Name: "t"}}
	runRefusals(t, f, []refusalCase{
		{"publication, no name", pub("", pm{}, pgmo.PublicationOptions{}), inv},
		{"publication, all and a table", pub("p", pm{AllTables: true, Tables: tb}, pgmo.PublicationOptions{}), inv},
		{"publication, except without all", pub("p", pm{Except: tb}, pgmo.PublicationOptions{}), inv},
		{"publication, a table with no schema", pub("p", pm{Tables: []*pgmo.PublicationTable{{Name: "t"}}}, pgmo.PublicationOptions{}), pgmo.ErrSchemaRequired},
		{"publication, a schema with no name", pub("p", pm{Schemas: []string{""}}, pgmo.PublicationOptions{}), inv},
		{"publication, except before 19", pub("p", pm{AllTables: true, Except: tb}, pgmo.PublicationOptions{}), ver},
		{"publication, sequences before 19", pub("p", pm{AllSequences: true}, pgmo.PublicationOptions{}), ver},
		{"publication, generated columns before 18", pub("p", pm{}, pgmo.PublicationOptions{GeneratedColumns: new("none")}), ver},
		{"publication set, nothing", func(ctx context.Context) error { return p.SetMembers(ctx, pm{}) }, inv},
		{"publication set, all before 19", func(ctx context.Context) error { return p.SetMembers(ctx, pm{AllTables: true}) }, ver},
		{"publication add, all", func(ctx context.Context) error { return p.AddMembers(ctx, pm{AllTables: true}) }, inv},
		{"subscription, no name", sub(cs{ConnInfo: "host=h", Publications: one}), inv},
		{"subscription, no connection", sub(cs{Name: "s", Publications: one}), inv},
		{"subscription, not a connection", sub(cs{Name: "s", ConnInfo: "nonsense", Publications: one}), inv},
		{"subscription, no publication", sub(cs{Name: "s", ConnInfo: "host=h"}), inv},
		{"subscription, publication twice", sub(cs{Name: "s", ConnInfo: "host=h", Publications: []string{"p", "p"}}), inv},
		{"subscription, server and connection", sub(cs{Name: "s", ConnInfo: "host=h", ForeignServer: "f", Publications: one}), inv},
		{"subscription, server before 19", sub(cs{Name: "s", ForeignServer: "f", Publications: one}), ver},
		{"subscription, parallel before 16", alter(so{Streaming: new("parallel")}), ver},
		{"subscription, password_required before 16", alter(so{PasswordRequired: new(true)}), ver},
		{"subscription, run_as_owner before 16", alter(so{RunAsOwner: new(true)}), ver},
		{"subscription, origin before 16", alter(so{OriginFilter: new("any")}), ver},
		{"subscription, failover before 17", alter(so{Failover: new(true)}), ver},
		{"subscription, alter two_phase before 18", alter(so{TwoPhase: new(true)}), ver},
		{"subscription, retention before 19", alter(so{RetainDeadTuples: new(true)}), ver},
		{"subscription, max retention before 19", alter(so{MaxRetention: new(time.Second)}), ver},
		{"subscription, receiver timeout before 19", alter(so{WALReceiverTimeout: new("1s")}), ver},
		{"subscription, sequences before 19", s.RefreshSequences, ver},
		{"subscription, no publications", func(ctx context.Context) error {
			return s.SetPublications(ctx, nil, pgmo.SubscriptionRefresh{})
		}, inv},
		{"slot, no name", func(ctx context.Context) error { return f.Server().DropReplicationSlot(ctx, "") }, inv},
	})

	// What cannot run in a transaction block is refused inside InTransaction,
	// in the transaction's own database too.
	srv := f.Server()
	own := srv.DatabaseRef(srv.CurrentDatabase())
	s = own.SubscriptionRef("s")
	for name, call := range map[string]func(context.Context) error{
		"create": func(ctx context.Context) error {
			_, err := own.CreateSubscription(ctx, cs{Name: "s", ConnInfo: "host=h", Publications: one})
			return err
		},
		"refresh": func(ctx context.Context) error {
			return s.RefreshPublication(ctx, pgmo.SubscriptionRefresh{})
		},
		"set publications": func(ctx context.Context) error {
			return s.SetPublications(ctx, one, pgmo.SubscriptionRefresh{})
		},
	} {
		err := srv.InTransaction(t.Context(), call)
		if !errors.Is(err, pgmo.ErrUnsupported) || !strings.Contains(err.Error(), "transaction block") {
			t.Errorf("%s inside InTransaction: %v", name, err)
		}
	}
}

func TestReplicationAlterNothingSendsNothing(t *testing.T) {
	f := pgmotest.New(t)
	d := f.Server().DatabaseRef("app")
	if err := errors.Join(d.PublicationRef("p").Alter(t.Context(), pgmo.PublicationOptions{}),
		d.SubscriptionRef("s").Alter(t.Context(), pgmo.SubscriptionOptions{})); err != nil {
		t.Fatal(err)
	}
	if q := f.Database("app").Queries(); len(q) != 0 {
		t.Errorf("sent %v", q)
	}
}

// A connection string's password reaches the server, and nothing else: a
// capture and an observer see the placeholder.
func TestSubscriptionSecrets(t *testing.T) {
	const shown = ` CONNECTION 'host=h password=''<insert password here>'''`
	const sent = ` CONNECTION 'host=h password=''s3 \\''cr3t'''`
	for _, w := range []struct {
		name, head, tail string
		write            func(ctx context.Context, d *pgmo.Database, conninfo, password string) error
	}{
		{"create", "CREATE SUBSCRIPTION s", " PUBLICATION p", func(ctx context.Context, d *pgmo.Database, conninfo, password string) error {
			_, err := d.CreateSubscription(ctx, pgmo.CreateSubscriptionRequest{Name: "s", ConnInfo: conninfo, Password: password, Publications: []string{"p"}})
			return err
		}},
		{"alter", "ALTER SUBSCRIPTION s", "", func(ctx context.Context, d *pgmo.Database, conninfo, password string) error {
			return d.SubscriptionRef("s").SetConnection(ctx, conninfo, password)
		}},
	} {
		// Given apart, and already in the string.
		for _, in := range [][2]string{{"host=h", "s3 'cr3t"}, {`host=h password='s3 \'cr3t'`, ""}} {
			f := pgmotest.New(t)
			app := f.Database("app")
			d := f.Server().DatabaseRef("app")
			ctx, script := pgmo.WithScript(t.Context())
			if err := w.write(ctx, d, in[0], in[1]); err != nil {
				t.Fatal(err)
			}
			if got := script.Entries()[0].SQL; got != w.head+shown+w.tail {
				t.Errorf("%s: captured %s", w.name, got)
			}
			var seen []string
			app.OnExec("SUBSCRIPTION", pgmotest.Fail(&pgconn.PgError{Code: "42501", Message: "denied"}))
			ctx = pgmo.WithStatementObserver(t.Context(), func(e pgmo.ScriptEntry) { seen = append(seen, e.SQL) })
			err := w.write(ctx, d, in[0], in[1])
			if !pgmo.IsPermissionDenied(err) || strings.Contains(err.Error(), "cr3t") || strings.Contains(strings.Join(seen, ""), "cr3t") {
				t.Errorf("%s: refused %v, observed %q", w.name, err, seen)
			}
			if q := app.Queries(); len(q) == 0 || strings.ReplaceAll(q[0].Text, " E'", " '") != w.head+sent+w.tail {
				t.Errorf("%s: sent %v\nwant %s", w.name, q, w.head+sent+w.tail)
			}
		}
	}
}

func TestReplicationWritesMirrorOnlyWhenApplied(t *testing.T) {
	d := pgmotest.New(t).Server().DatabaseRef("app")
	for _, scripting := range []bool{true, false} {
		ctx := t.Context()
		if scripting {
			ctx, _ = pgmo.WithScript(ctx)
		}
		p, s := d.PublicationRef("p"), d.SubscriptionRef("s")
		if err := errors.Join(p.Alter(ctx, pgmo.PublicationOptions{Operations: &pgmo.PublicationOperations{Truncate: true}, ViaRoot: new(true)}),
			s.Enable(ctx), s.Skip(ctx, 7), s.SetPublications(ctx, []string{"q"}, pgmo.SubscriptionRefresh{Skip: true}), s.Rename(ctx, "s2")); err != nil {
			t.Fatal(err)
		}
		for what, mirrored := range map[string]bool{"truncate": p.Truncate, "via root": p.ViaRoot, "enabled": s.Enabled,
			"skip": s.SkipLSN == 7, "publications": len(s.Publications) == 1, "name": s.Name == "s2"} {
			if mirrored == scripting {
				t.Errorf("scripting %v: %s mirrored %v", scripting, what, mirrored)
			}
		}
	}
}
