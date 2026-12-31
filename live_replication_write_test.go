//go:build livedb

package pgmo

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/radix29/pgmo/pgsql"
)

// TestLiveReplicationWrites runs every logical replication write between two
// throwaway databases of one cluster, connected as TestLiveLogicalReplication
// connects them: a publication's life, a subscription's, and the slot a
// KeepSlot drop leaves. P16.3.
func TestLiveReplicationWrites(t *testing.T) {
	admin, ctx, done := liveDBTimeout(t, 2*time.Minute)
	t.Cleanup(done)
	stamp := time.Now().UnixNano()
	pubDB, subDB := fmt.Sprintf("pgmo_live_rw_pub_%d", stamp), fmt.Sprintf("pgmo_live_rw_sub_%d", stamp)
	slot, role := fmt.Sprintf("pgmo_live_rw_%d", stamp), fmt.Sprintf("pgmo_live_rw_r_%d", stamp)
	exec := func(q Querier, stmts ...string) {
		t.Helper()
		for _, stmt := range stmts {
			if _, err := q.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec(admin, "CREATE ROLE "+role+" SUPERUSER")
	t.Cleanup(func() { admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })
	for _, name := range []string{pubDB, subDB} {
		exec(admin, "CREATE DATABASE "+name)
		t.Cleanup(func() {
			if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
				t.Errorf("drop database: %v", err)
			}
		})
	}
	var port, sockets string
	ok("settings", admin.QueryRow(ctx, "SELECT pg_catalog.current_setting('port'), pg_catalog.current_setting('unix_socket_directories')").Scan(&port, &sockets))
	socket, _, _ := strings.Cut(sockets, ",")

	s, err := Connect(ctx, ConnectionOptions{ConnString: *liveConnString, Database: pubDB, ApplicationName: "pgmo - live replication writes"})
	ok("connect", err)
	t.Cleanup(s.Close)
	num := int(s.Version())
	pd, sd := s.DatabaseRef(pubDB), s.DatabaseRef(subDB)
	pubQ, subQ := s.DatabaseQuerier(pubDB), s.DatabaseQuerier(subDB)
	exec(pubQ, `CREATE SCHEMA more`, `CREATE TABLE more.m (a integer PRIMARY KEY)`)
	for _, q := range []Querier{pubQ, subQ} {
		exec(q, `CREATE TABLE t (a integer PRIMARY KEY, b text)`, `CREATE TABLE "U u" (a integer PRIMARY KEY)`)
	}
	exec(pubQ, `INSERT INTO t VALUES (1, 'one'), (-1, 'minus')`)

	// The publication.
	tt := &PublicationTable{Schema: "public", Name: "t", Columns: []string{"a", "b"}, RowFilter: "a > 0"}
	uu := &PublicationTable{Schema: "public", Name: "U u"}
	p, err := pd.CreatePublication(ctx, CreatePublicationRequest{Name: `P "1"`, Members: PublicationMembers{Tables: []*PublicationTable{tt}},
		Options: PublicationOptions{Operations: &PublicationOperations{Insert: true}}})
	ok("create publication", err)
	if p.OID == 0 || !p.Insert || p.Update {
		t.Errorf("created %+v", *p)
	}
	ok("alter", p.Alter(ctx, PublicationOptions{Operations: &PublicationOperations{Insert: true, Update: true, Delete: true}, ViaRoot: new(true)}))
	if atLeast(num, PostgreSQL18) {
		ok("generated columns", p.Alter(ctx, PublicationOptions{GeneratedColumns: new("stored")}))
	}
	names := func() string {
		t.Helper()
		ts, err := p.Tables(ctx)
		ok("tables", err)
		ss, err := p.Schemas(ctx)
		ok("schemas", err)
		var out []string
		for _, x := range ts {
			out = append(out, x.Name)
		}
		return strings.Join(append(out, ss...), ",")
	}
	want := func(what, list string) {
		t.Helper()
		if got := names(); got != list {
			t.Errorf("after %s: %q, want %q", what, got, list)
		}
	}
	ok("add", p.AddMembers(ctx, PublicationMembers{Tables: []*PublicationTable{uu}}))
	want("add", "U u,t")
	ok("drop members", p.DropMembers(ctx, PublicationMembers{Tables: []*PublicationTable{tt, uu}}))
	want("drop", "")
	ok("set", p.SetMembers(ctx, PublicationMembers{Schemas: []string{"more"}, Tables: []*PublicationTable{uu}}))
	want("set", "U u,more")
	// What was read goes back as it was.
	ok("set", p.SetMembers(ctx, PublicationMembers{Tables: []*PublicationTable{tt}}))
	read, err := p.Tables(ctx)
	ok("tables", err)
	ok("set as read", p.SetMembers(ctx, PublicationMembers{Tables: read}))
	again, err := p.Tables(ctx)
	if err != nil || len(again) != 1 || !slices.Equal(again[0].Columns, read[0].Columns) || again[0].RowFilter != read[0].RowFilter {
		t.Errorf("set as read: %+v, %v", again, err)
	}
	ok("comment", p.SetComment(ctx, "c"))
	ok("owner", p.SetOwner(ctx, role))
	ok("rename", p.Rename(ctx, "p1"))
	if got, err := pd.PublicationByName(ctx, "p1"); err != nil || got.Comment != "c" || got.Owner != role || !got.ViaRoot || got.Truncate {
		t.Errorf("publication = %+v, %v", got, err)
	}
	if atLeast(num, PostgreSQL19) {
		all, err := pd.CreatePublication(ctx, CreatePublicationRequest{Name: "everything", Members: PublicationMembers{AllTables: true, AllSequences: true, Except: []*PublicationTable{uu}}})
		ok("create for all", err)
		if x, err := all.ExceptTables(ctx); err != nil || len(x) != 1 || !all.AllSequences {
			t.Errorf("all = %+v, except %v, %v", *all, x, err)
		}
		ok("set all", all.SetMembers(ctx, PublicationMembers{AllTables: true}))
		ok("drop", all.Drop(ctx, DropOptions{}))
	}

	// The subscription, over a slot made first: the publisher is this cluster.
	exec(pubQ, `SELECT pg_catalog.pg_create_logical_replication_slot(`+pgsql.QuoteLiteral(slot)+`, 'pgoutput')`)
	conninfo := fmt.Sprintf("host=%s port=%s dbname=%s user=postgres", strings.TrimSpace(socket), port, pubDB)
	name := slot + "_s"
	t.Cleanup(func() {
		bg := context.Background()
		var left []string
		for _, n := range []string{name, name + "2"} {
			if x, err := sd.SubscriptionByName(bg, n); err == nil {
				left = append(left, n)
				if err := x.Drop(bg, DropSubscriptionOptions{KeepSlot: true}); err != nil {
					t.Errorf("drop %s: %v", n, err)
				}
			}
		}
		if len(left) > 0 {
			t.Errorf("subscriptions left: %q", left)
		}
		if _, err := admin.Exec(bg, `SELECT pg_catalog.pg_drop_replication_slot(slot_name) FROM pg_catalog.pg_replication_slots WHERE slot_name = $1`, slot); err != nil {
			t.Errorf("drop slot: %v", err)
		}
	})
	opts := SubscriptionOptions{SlotName: &slot, SynchronousCommit: new("local"), Binary: new(true), Streaming: new("on"), DisableOnError: new(true)}
	if atLeast(num, PostgreSQL16) {
		opts.OriginFilter, opts.RunAsOwner, opts.PasswordRequired, opts.Streaming = new("none"), new(true), new(true), new("parallel")
	}
	sub, err := sd.CreateSubscription(ctx, CreateSubscriptionRequest{Name: name, ConnInfo: conninfo, Password: "unused by peer",
		Publications: []string{"p1"}, CreateSlot: new(false), Options: opts})
	ok("create subscription", err)
	if !sub.Enabled || sub.SlotName != slot || !sub.Binary || !sub.DisableOnError || sub.SynchronousCommit != "local" ||
		strings.Contains(sub.ConnInfo, "unused") || sub.Streaming != *opts.Streaming || (sub.OriginFilter == "none") != atLeast(num, PostgreSQL16) {
		t.Errorf("created %+v", *sub)
	}
	ready := func(tables ...string) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			ts, err := sub.Tables(ctx)
			ok("subscription tables", err)
			var got []string
			for _, x := range ts {
				if x.State == SubscriptionTableReady {
					got = append(got, x.Name)
				}
			}
			if slices.Sort(got); slices.Equal(got, tables) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("ready after 30 s: %q, want %q", got, tables)
			}
		}
	}
	ready("t")
	var rows int
	if err := subQ.QueryRow(ctx, `SELECT count(*) FROM t`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("replicated %d rows, %v; want 1 (the filter)", rows, err)
	}
	ok("add a table", pd.PublicationRef("p1").AddMembers(ctx, PublicationMembers{Tables: []*PublicationTable{uu}}))
	ok("refresh", sub.RefreshPublication(ctx, SubscriptionRefresh{NoCopy: true}))
	ready("U u", "t")
	ok("options", sub.Alter(ctx, SubscriptionOptions{Binary: new(false), Streaming: new("off")}))
	_, err = pd.CreatePublication(ctx, CreatePublicationRequest{Name: "p2"})
	ok("second publication", err)
	ok("publications", sub.SetPublications(ctx, []string{"p1", "p2"}, SubscriptionRefresh{}))
	ok("skip", sub.Skip(ctx, 0xFFFFFFFF00000000))
	ok("skip none", sub.Skip(ctx, 0))
	if atLeast(num, PostgreSQL19) {
		ok("sequences", sub.RefreshSequences(ctx))
		ok("19's options", sub.Alter(ctx, SubscriptionOptions{WALReceiverTimeout: new("5s"), MaxRetention: new(2 * time.Second)}))
	}
	ok("disable", sub.Disable(ctx))
	ok("publications, disabled", sub.SetPublications(ctx, []string{"p1"}, SubscriptionRefresh{Skip: true}))
	ok("connection", sub.SetConnection(ctx, conninfo+" application_name=x", ""))
	ok("enable", sub.Enable(ctx))
	ok("comment", sub.SetComment(ctx, "s"))
	ok("rename", sub.Rename(ctx, name+"2"))
	ok("owner", sub.SetOwner(ctx, role))
	got, err := sd.SubscriptionByName(ctx, name+"2")
	if err != nil || got.Comment != "s" || got.Owner != role || !got.Enabled || got.Binary || got.Streaming != "off" ||
		!slices.Equal(got.Publications, []string{"p1"}) || !strings.HasSuffix(got.ConnInfo, "application_name=x") {
		t.Errorf("subscription = %+v, %v", got, err)
	}
	ok("drop keeping the slot", sub.Drop(ctx, DropSubscriptionOptions{KeepSlot: true}))
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		x, err := s.ReplicationSlotByName(ctx, slot)
		ok("the slot left", err)
		if !x.Active || time.Now().After(deadline) {
			break
		}
	}
	ok("drop slot", s.DropReplicationSlot(ctx, slot))

	// Without KeepSlot the slot goes too.
	exec(pubQ, `SELECT pg_catalog.pg_create_logical_replication_slot(`+pgsql.QuoteLiteral(slot)+`, 'pgoutput')`)
	sub, err = sd.CreateSubscription(ctx, CreateSubscriptionRequest{Name: name, ConnInfo: conninfo, Publications: []string{"p1"},
		CreateSlot: new(false), Enabled: new(false), CopyData: new(false), Options: SubscriptionOptions{SlotName: &slot}})
	ok("create disabled", err)
	ok("drop", sub.Drop(ctx, DropSubscriptionOptions{}))
	if x, err := s.ReplicationSlotByName(ctx, slot); err == nil {
		t.Errorf("the slot outlived its subscription: %+v", *x)
	}
	// connect = false reaches no publisher.
	sub, err = sd.CreateSubscription(ctx, CreateSubscriptionRequest{Name: name, ConnInfo: "host=/nonexistent", Publications: []string{"p1"}, Connect: new(false)})
	ok("create unconnected", err)
	if sub.Enabled {
		t.Error("a subscription not connected is enabled")
	}
	if err := sub.Drop(ctx, DropSubscriptionOptions{}); err == nil {
		t.Error("dropped, and its slot on a publisher that is not there")
	}
	ok("drop unreachable", sub.Drop(ctx, DropSubscriptionOptions{KeepSlot: true}))
}
