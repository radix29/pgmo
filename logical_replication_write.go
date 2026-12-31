package pgmo

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/pgmo/pgsql"
)

// ============================================================
// Logical replication writes
// ============================================================
//
// logical_replication_write.go is the writes of logical replication (P16.3):
// CREATE, ALTER, OWNER TO, RENAME TO, DROP and COMMENT ON of a publication
// and a subscription, a publication's members, a subscription's connection,
// publications, refresh and skip, and the drop of a replication slot. Who
// may is left to the server (42501): a publication takes CREATE on the
// database and the ownership of each table (FOR ALL TABLES and TABLES IN
// SCHEMA a superuser), a subscription a superuser, or from 16
// pg_create_subscription and CREATE on the database.
//
// A subscription's connection string can hold a password, which the server
// presents to the publisher: it is sent as it is, and never captured or
// observed. Its statements run in the subscription's own database.
//
// CREATE SUBSCRIPTION connects to the publisher and makes a slot there
// (unless told not to), and DROP SUBSCRIPTION drops it, so both wait on
// another server. On a publisher in the same cluster, creating the slot
// waits for the very transaction that asks for it, for ever: make the slot
// first and pass CreateSlot false.

// ------------------------------------------------------------
// Publications
// ------------------------------------------------------------

// PublicationMembers are what a publication publishes: FOR ALL TABLES,
// FOR ALL SEQUENCES (PostgreSQL 19) or both, or else the tables and schemas
// named. The zero value is a publication of nothing.
type PublicationMembers struct {
	AllTables, AllSequences bool

	// Except are the tables AllTables leaves out (PostgreSQL 19).
	Except []*PublicationTable

	// Tables are published with their Columns and RowFilter, each by its
	// Schema and Name alone (ONLY): a table inheriting from one is a member
	// of its own. RowFilter is SQL, written as it is.
	Tables []*PublicationTable

	// Schemas are those every table of which is published.
	Schemas []string
}

// clause is the members as FOR and SET take them, "" for none.
func (m PublicationMembers) clause(num int) (string, error) {
	all := m.AllTables || m.AllSequences
	switch {
	case all && len(m.Tables)+len(m.Schemas) > 0:
		return "", invalidf("a publication of all tables or sequences names no table or schema")
	case len(m.Except) > 0 && !m.AllTables:
		return "", invalidf("tables are left out of all tables only")
	case (m.AllSequences || len(m.Except) > 0) && before(num, PostgreSQL19):
		return "", refusalf(ErrUnsupportedVersion, "publishing all sequences, or all tables but some, needs %s or later; the server is %s",
			PostgreSQL19, ServerVersion(num))
	}
	for _, t := range slices.Concat(m.Tables, m.Except) {
		if err := checkQualified("publication table", t.Schema, t.Name); err != nil {
			return "", err
		}
	}
	if slices.Contains(m.Schemas, "") {
		return "", invalidf("a schema with no name")
	}
	return publicationMemberList(&Publication{AllTables: m.AllTables, AllSequences: m.AllSequences}, m.Tables, m.Except, m.Schemas), nil
}

// PublicationOperations are the operations published (WITH (publish = …)).
type PublicationOperations struct{ Insert, Update, Delete, Truncate bool }

// PublicationOptions are the options of a publication: a nil field is the
// server's default in CreatePublication and no change in Alter.
type PublicationOptions struct {
	Operations *PublicationOperations

	// ViaRoot is publish_via_partition_root.
	ViaRoot *bool

	// GeneratedColumns is publish_generated_columns, "none" or "stored"
	// (PostgreSQL 18).
	GeneratedColumns *string
}

// list is the options as WITH and SET take them, "" for none.
func (o PublicationOptions) list(num int) (string, error) {
	var opts []string
	if p := o.Operations; p != nil {
		opts = append(opts, "publish = "+pgsql.QuoteLiteral(publishedOperations(p.Insert, p.Update, p.Delete, p.Truncate)))
	}
	if o.ViaRoot != nil {
		opts = append(opts, "publish_via_partition_root = "+strconv.FormatBool(*o.ViaRoot))
	}
	if g := o.GeneratedColumns; g != nil {
		if before(num, PostgreSQL18) {
			return "", refusalf(ErrUnsupportedVersion, "publish_generated_columns needs %s or later; the server is %s", PostgreSQL18, ServerVersion(num))
		}
		opts = append(opts, "publish_generated_columns = "+pgsql.QuoteLiteral(*g))
	}
	return strings.Join(opts, ", "), nil
}

// CreatePublicationRequest describes a new publication.
type CreatePublicationRequest struct {
	Name    string
	Members PublicationMembers
	Options PublicationOptions
}

// CreatePublication creates the publication req describes (CREATE
// PUBLICATION), and returns it read back from the catalog — or, under
// Scripting(ctx), the PublicationRef handle. A server whose wal_level is not
// logical creates it with a warning.
func (d *Database) CreatePublication(ctx context.Context, req CreatePublicationRequest) (*Publication, error) {
	p := d.PublicationRef(req.Name)
	o, err := p.ddl("create")
	if err != nil {
		return nil, err
	}
	num := int(d.server.version)
	members, err := req.Members.clause(num)
	if err != nil {
		return nil, fmt.Errorf("pgmo: %s: %w", o.op("create"), err)
	}
	opts, err := req.Options.list(num)
	if err != nil {
		return nil, fmt.Errorf("pgmo: %s: %w", o.op("create"), err)
	}
	stmt := "CREATE PUBLICATION " + o.name
	if members != "" {
		stmt += " FOR " + members
	}
	if opts != "" {
		stmt += " WITH (" + opts + ")"
	}
	if err := o.do(ctx, "create", stmt); err != nil {
		return nil, err
	}
	return createdObject(ctx, p, func() (*Publication, error) { return d.PublicationByName(ctx, req.Name) })
}

// Alter changes the publication's options (ALTER PUBLICATION … SET (…)) in
// one statement; no change sends nothing. They are mirrored (not under
// WithScript).
func (p *Publication) Alter(ctx context.Context, c PublicationOptions) error {
	err := alterObject(ctx, p.ddl, func() (string, error) {
		opts, err := c.list(int(p.db.server.version))
		if err != nil || opts == "" {
			return "", err
		}
		return " SET (" + opts + ")", nil
	})
	if err != nil {
		return err
	}
	if o := c.Operations; o != nil {
		setIfApplied(ctx, &p.Insert, o.Insert)
		setIfApplied(ctx, &p.Update, o.Update)
		setIfApplied(ctx, &p.Delete, o.Delete)
		setIfApplied(ctx, &p.Truncate, o.Truncate)
	}
	setPtrIfApplied(ctx, &p.ViaRoot, c.ViaRoot)
	setPtrIfApplied(ctx, &p.GeneratedColumns, c.GeneratedColumns)
	return nil
}

// SetMembers replaces what the publication publishes with m (ALTER
// PUBLICATION … SET). The server has no SET of nothing: empty one with
// DropMembers. It takes AllTables and AllSequences from PostgreSQL 19 only,
// and refuses tables and schemas for a publication made FOR ALL (55000).
func (p *Publication) SetMembers(ctx context.Context, m PublicationMembers) error {
	return p.alterMembers(ctx, "SET", m)
}

// AddMembers adds the tables and schemas of m (ALTER PUBLICATION … ADD),
// each one the publication does not have (42710).
func (p *Publication) AddMembers(ctx context.Context, m PublicationMembers) error {
	return p.alterMembers(ctx, "ADD", m)
}

// DropMembers takes the tables and schemas of m, each one the publication
// has (42704), out of it (ALTER PUBLICATION … DROP). A table's Columns and
// RowFilter are not looked at.
func (p *Publication) DropMembers(ctx context.Context, m PublicationMembers) error {
	bare := m
	bare.Tables = make([]*PublicationTable, len(m.Tables))
	for i, t := range m.Tables {
		bare.Tables[i] = &PublicationTable{Schema: t.Schema, Name: t.Name}
	}
	return p.alterMembers(ctx, "DROP", bare)
}

func (p *Publication) alterMembers(ctx context.Context, action string, m PublicationMembers) error {
	return alterObject(ctx, p.ddl, func() (string, error) {
		num := int(p.db.server.version)
		if m.AllTables || m.AllSequences {
			if action != "SET" {
				return "", invalidf("all tables and all sequences are set, not added or dropped")
			}
			if before(num, PostgreSQL19) {
				return "", refusalf(ErrUnsupportedVersion, "changing a publication to all tables or sequences needs %s or later; the server is %s",
					PostgreSQL19, ServerVersion(num))
			}
		}
		members, err := m.clause(num)
		if err != nil {
			return "", err
		}
		if members == "" {
			return "", invalidf("no table or schema")
		}
		return " " + action + " " + members, nil
	})
}

// SetOwner makes role the publication's owner, mirrored onto Owner (not
// under WithScript).
func (p *Publication) SetOwner(ctx context.Context, role string) error {
	return ownObject(ctx, p.ddl, role, &p.Owner)
}

// SetComment sets the publication's comment, "" removing it, mirrored onto
// Comment (not under WithScript).
func (p *Publication) SetComment(ctx context.Context, text string) error {
	return commentObject(ctx, p.ddl, text, &p.Comment)
}

func (p *Publication) ddl(verb string) (ddlObject, error) {
	if p.Name == "" {
		return ddlObject{}, invalidf("pgmo: %s publication: no name", verb)
	}
	return ddlObject{keyword: "PUBLICATION", name: pgsql.QuoteIdent(p.Name), run: p.db.exec}, nil
}

// Drop drops the publication (DROP PUBLICATION). Nothing in the database
// depends on one, but a subscriber's workers fail from then on.
func (p *Publication) Drop(ctx context.Context, opts DropOptions) error {
	return dropObject(ctx, p.ddl, opts)
}

// Rename renames the publication (ALTER PUBLICATION … RENAME TO), mirrored
// onto Name (not under WithScript). Its subscriptions name it by its old
// name still.
func (p *Publication) Rename(ctx context.Context, newName string) error {
	return renameObject(ctx, p.ddl, newName, &p.Name)
}

// ------------------------------------------------------------
// Subscriptions
// ------------------------------------------------------------

// SubscriptionOptions are the options of a subscription: a nil field is the
// server's default in CreateSubscription and no change in Alter.
type SubscriptionOptions struct {
	// SlotName is the publisher's slot, "" for NONE; the default is the
	// subscription's name. Changing it takes a disabled subscription.
	SlotName *string

	// SynchronousCommit is the apply workers' synchronous_commit.
	SynchronousCommit *string

	Binary *bool

	// Streaming is "off", "on" or "parallel" (PostgreSQL 16).
	Streaming *string

	// TwoPhase is two_phase. Alter takes it from PostgreSQL 18, of a
	// disabled subscription.
	TwoPhase *bool

	DisableOnError *bool

	// PasswordRequired, RunAsOwner and OriginFilter ("any" or "none") are
	// PostgreSQL 16's. PasswordRequired false is a superuser's to set.
	PasswordRequired, RunAsOwner *bool
	OriginFilter                 *string

	// Failover is PostgreSQL 17's; Alter takes it of a disabled
	// subscription, and connects to the publisher.
	Failover *bool

	// RetainDeadTuples, MaxRetention (0 for no limit) and WALReceiverTimeout
	// ("-1" for the server's own) are PostgreSQL 19's.
	RetainDeadTuples   *bool
	MaxRetention       *time.Duration
	WALReceiverTimeout *string
}

// list is the options as name = value, none for no option.
func (o SubscriptionOptions) list(num int) ([]string, error) {
	var opts []string
	var refused error
	add := func(name, value string) { opts = append(opts, name+" = "+value) }
	flag := func(name string, v *bool) {
		if v != nil {
			add(name, strconv.FormatBool(*v))
		}
	}
	text := func(name string, v *string) {
		if v != nil {
			add(name, pgsql.QuoteLiteral(*v))
		}
	}
	// needs refuses the option name, set, on a server older than the since old
	// compared it with.
	needs := func(set, old bool, name string, since ServerVersion) {
		if set && old && refused == nil {
			refused = refusalf(ErrUnsupportedVersion, "%s needs %s or later; the server is %s", name, since, ServerVersion(num))
		}
	}
	if o.SlotName != nil && *o.SlotName == "" {
		add("slot_name", "NONE")
	} else {
		text("slot_name", o.SlotName)
	}
	text("synchronous_commit", o.SynchronousCommit)
	flag("binary", o.Binary)
	text("streaming", o.Streaming)
	flag("two_phase", o.TwoPhase)
	flag("disable_on_error", o.DisableOnError)

	before16 := before(num, PostgreSQL16)
	needs(o.Streaming != nil && *o.Streaming == "parallel", before16, "streaming = parallel", PostgreSQL16)
	needs(o.PasswordRequired != nil, before16, "password_required", PostgreSQL16)
	needs(o.RunAsOwner != nil, before16, "run_as_owner", PostgreSQL16)
	needs(o.OriginFilter != nil, before16, "origin", PostgreSQL16)
	flag("password_required", o.PasswordRequired)
	flag("run_as_owner", o.RunAsOwner)
	text("origin", o.OriginFilter)

	needs(o.Failover != nil, before(num, PostgreSQL17), "failover", PostgreSQL17)
	flag("failover", o.Failover)

	before19 := before(num, PostgreSQL19)
	needs(o.RetainDeadTuples != nil, before19, "retain_dead_tuples", PostgreSQL19)
	needs(o.MaxRetention != nil, before19, "max_retention_duration", PostgreSQL19)
	needs(o.WALReceiverTimeout != nil, before19, "wal_receiver_timeout", PostgreSQL19)
	flag("retain_dead_tuples", o.RetainDeadTuples)
	if o.MaxRetention != nil {
		add("max_retention_duration", strconv.FormatInt(o.MaxRetention.Milliseconds(), 10))
	}
	text("wal_receiver_timeout", o.WALReceiverTimeout)
	return opts, refused
}

// CreateSubscriptionRequest describes a new subscription.
type CreateSubscriptionRequest struct {
	Name string

	// ConnInfo is the libpq connection string to the publisher, as the
	// subscriber's server resolves it, and Password a password to add to it,
	// "" for none. ForeignServer connects through a foreign server's options
	// and user mapping instead (PostgreSQL 19).
	ConnInfo, Password string
	ForeignServer      string

	// Publications are the publisher's publications to subscribe to.
	Publications []string

	Options SubscriptionOptions

	// Connect false makes the subscription without reaching the publisher:
	// disabled, with no slot made and no table known. Enabled, CreateSlot and
	// CopyData (the tables' rows as they are now, before the changes) cannot
	// be true with it. Nil is the server's default, true for each.
	Connect, Enabled, CreateSlot, CopyData *bool
}

// makesSlot reports whether the CREATE makes a slot on the publisher.
func (r CreateSubscriptionRequest) makesSlot() bool {
	return (r.Connect == nil || *r.Connect) && (r.CreateSlot == nil || *r.CreateSlot)
}

// CreateSubscription creates the subscription req describes (CREATE
// SUBSCRIPTION), and returns it read back from the catalog — or, under
// Scripting(ctx), the SubscriptionRef handle. A WithScript capture holds
// PasswordPlaceholder for a password, inside the connection string's
// literal, unless ctx carries WithScriptSecrets. One that makes a slot
// cannot run inside InTransaction.
func (d *Database) CreateSubscription(ctx context.Context, req CreateSubscriptionRequest) (*Subscription, error) {
	s := d.SubscriptionRef(req.Name)
	o, err := s.ddl("create")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Subscription, error) {
		return nil, fmt.Errorf("pgmo: %s: %w", o.op("create"), err)
	}
	num := int(d.server.version)
	var sent, shown string
	switch {
	case req.ForeignServer == "":
		if sent, shown, err = connectionClause(req.ConnInfo, req.Password); err != nil {
			return nil, err
		}
	case req.ConnInfo != "" || req.Password != "":
		return fail(invalidf("a foreign server and a connection string"))
	case before(num, PostgreSQL19):
		return fail(refusalf(ErrUnsupportedVersion, "a subscription through a foreign server needs %s or later; the server is %s", PostgreSQL19, ServerVersion(num)))
	default:
		sent = " SERVER " + pgsql.QuoteIdent(req.ForeignServer)
		shown = sent
	}
	pubs, err := publicationNames(req.Publications)
	if err != nil {
		return fail(err)
	}
	if req.makesSlot() {
		if err := refuseInTx(ctx, d.server, o.op("create")); err != nil {
			return nil, err
		}
	}
	var opts []string
	for _, f := range []struct {
		name  string
		value *bool
	}{{"connect", req.Connect}, {"enabled", req.Enabled}, {"create_slot", req.CreateSlot}, {"copy_data", req.CopyData}} {
		if f.value != nil {
			opts = append(opts, f.name+" = "+strconv.FormatBool(*f.value))
		}
	}
	more, err := req.Options.list(num)
	if err != nil {
		return fail(err)
	}
	tail := " PUBLICATION " + pubs
	if opts = append(opts, more...); len(opts) > 0 {
		tail += " WITH (" + strings.Join(opts, ", ") + ")"
	}
	head := "CREATE SUBSCRIPTION " + o.name
	if _, err := d.server.execInSecret(ctx, d.Name, head+sent+tail, head+shown+tail); err != nil {
		return fail(err)
	}
	return createdObject(ctx, s, func() (*Subscription, error) { return d.SubscriptionByName(ctx, req.Name) })
}

// connectionClause is " CONNECTION '…'" for conninfo with password added:
// as sent, and as shown, each secret PasswordPlaceholder. Its error is whole,
// as parseConnString's is.
func connectionClause(conninfo, password string) (sent, shown string, err error) {
	if strings.TrimSpace(conninfo) == "" {
		return "", "", invalidf("pgmo: connection string: empty")
	}
	kv, err := parseConnString(conninfo)
	if err != nil {
		return "", "", err
	}
	if password != "" {
		kv["password"] = password
		conninfo = renderKeywordValue(kv, false)
	}
	hidden, secret := maps.Clone(kv), false
	for k, v := range kv {
		if v != "" && isConnInfoSecret(k) {
			hidden[k], secret = PasswordPlaceholder, true
		}
	}
	sent = " CONNECTION " + pgsql.QuoteLiteral(conninfo)
	if !secret {
		return sent, sent, nil
	}
	return sent, " CONNECTION " + pgsql.QuoteLiteral(renderKeywordValue(hidden, false)), nil
}

// publicationNames is the PUBLICATION list: at least one name, none twice.
func publicationNames(names []string) (string, error) {
	if len(names) == 0 {
		return "", invalidf("no publication")
	}
	for i, n := range names {
		switch {
		case n == "":
			return "", invalidf("a publication with no name")
		case slices.Contains(names[:i], n):
			return "", invalidf("publication %q is given twice", n)
		}
	}
	return identList(names), nil
}

// Alter changes the subscription's options (ALTER SUBSCRIPTION … SET (…)) in
// one statement; no change sends nothing. None is mirrored: read the
// subscription again.
func (s *Subscription) Alter(ctx context.Context, c SubscriptionOptions) error {
	return alterObject(ctx, s.ddl, func() (string, error) {
		num := int(s.srv.version)
		opts, err := c.list(num)
		if err == nil && c.TwoPhase != nil && before(num, PostgreSQL18) {
			err = refusalf(ErrUnsupportedVersion, "changing two_phase needs %s or later; the server is %s", PostgreSQL18, ServerVersion(num))
		}
		if err != nil || len(opts) == 0 {
			return "", err
		}
		return " SET (" + strings.Join(opts, ", ") + ")", nil
	})
}

// Enable starts the subscription (ALTER SUBSCRIPTION … ENABLE), which needs
// a slot name; Disable stops its workers. Both mirror onto Enabled (not under
// WithScript).
func (s *Subscription) Enable(ctx context.Context) error { return s.setEnabled(ctx, " ENABLE", true) }

// Disable stops the subscription: see Enable.
func (s *Subscription) Disable(ctx context.Context) error {
	return s.setEnabled(ctx, " DISABLE", false)
}

func (s *Subscription) setEnabled(ctx context.Context, action string, on bool) error {
	err := alterObject(ctx, s.ddl, func() (string, error) { return action, nil })
	if err == nil {
		setIfApplied(ctx, &s.Enabled, on)
	}
	return err
}

// SetConnection makes conninfo, with password added when it is not "", the
// connection string to the publisher (ALTER SUBSCRIPTION … CONNECTION),
// replacing the whole of it, its password too. It is sent and captured as
// CreateSubscription's, and not mirrored.
func (s *Subscription) SetConnection(ctx context.Context, conninfo, password string) error {
	o, err := s.ddl("alter")
	if err != nil {
		return err
	}
	sent, shown, err := connectionClause(conninfo, password)
	if err != nil {
		return err
	}
	head := "ALTER SUBSCRIPTION " + o.name
	if _, err := s.srv.execInSecret(ctx, s.Database, head+sent, head+shown); err != nil {
		return fmt.Errorf("pgmo: %s: %w", o.op("alter"), err)
	}
	return nil
}

// SubscriptionRefresh is whether, and how, a subscription reads its
// publications' tables again from the publisher.
type SubscriptionRefresh struct {
	// Skip leaves the tables as they are; a disabled subscription takes no
	// other. SetPublications alone looks at it.
	Skip bool

	// NoCopy subscribes to a table's changes without copying the rows it has
	// already.
	NoCopy bool
}

// SetPublications makes names the publications subscribed to (ALTER
// SUBSCRIPTION … SET PUBLICATION), mirrored onto Publications (not under
// WithScript). Unless r skips it, the tables are refreshed too, which cannot
// run inside InTransaction and which the server refuses of a disabled
// subscription.
func (s *Subscription) SetPublications(ctx context.Context, names []string, r SubscriptionRefresh) error {
	if !r.Skip {
		if err := s.refuseRefreshInTx(ctx); err != nil {
			return err
		}
	}
	err := alterObject(ctx, s.ddl, func() (string, error) {
		pubs, err := publicationNames(names)
		if err != nil {
			return "", err
		}
		with := ""
		switch {
		case r.Skip:
			with = " WITH (refresh = false)"
		case r.NoCopy:
			with = " WITH (copy_data = false)"
		}
		return " SET PUBLICATION " + pubs + with, nil
	})
	if err == nil {
		setIfApplied(ctx, &s.Publications, slices.Clone(names))
	}
	return err
}

// RefreshPublication reads the publications' tables from the publisher
// again, subscribing to those added and dropping those gone (ALTER
// SUBSCRIPTION … REFRESH PUBLICATION). The server refuses it of a disabled
// subscription, and it cannot run inside InTransaction. r.Skip is not looked
// at.
func (s *Subscription) RefreshPublication(ctx context.Context, r SubscriptionRefresh) error {
	if err := s.refuseRefreshInTx(ctx); err != nil {
		return err
	}
	return alterObject(ctx, s.ddl, func() (string, error) {
		if r.NoCopy {
			return " REFRESH PUBLICATION WITH (copy_data = false)", nil
		}
		return " REFRESH PUBLICATION", nil
	})
}

// RefreshSequences copies the subscribed sequences' values again (ALTER
// SUBSCRIPTION … REFRESH SEQUENCES, PostgreSQL 19). The server refuses it of
// a disabled subscription.
func (s *Subscription) RefreshSequences(ctx context.Context) error {
	return alterObject(ctx, s.ddl, func() (string, error) {
		if num := int(s.srv.version); before(num, PostgreSQL19) {
			return "", refusalf(ErrUnsupportedVersion, "refreshing sequences needs %s or later; the server is %s", PostgreSQL19, ServerVersion(num))
		}
		return " REFRESH SEQUENCES", nil
	})
}

func (s *Subscription) refuseRefreshInTx(ctx context.Context) error {
	o, err := s.ddl("refresh")
	if err != nil {
		return err
	}
	return refuseInTx(ctx, s.srv, o.op("refresh"))
}

// Skip has the apply worker skip the whole remote transaction that finished
// at lsn, once (ALTER SUBSCRIPTION … SKIP), 0 taking the request back:
// mirrored onto SkipLSN (not under WithScript). A superuser's.
func (s *Subscription) Skip(ctx context.Context, lsn LSN) error {
	err := alterObject(ctx, s.ddl, func() (string, error) {
		if lsn == 0 {
			return " SKIP (lsn = NONE)", nil
		}
		return " SKIP (lsn = " + pgsql.QuoteLiteral(lsn.String()) + ")", nil
	})
	if err == nil {
		setIfApplied(ctx, &s.SkipLSN, lsn)
	}
	return err
}

// SetOwner makes role the subscription's owner, mirrored onto Owner (not
// under WithScript). Before PostgreSQL 16 role is a superuser.
func (s *Subscription) SetOwner(ctx context.Context, role string) error {
	return ownObject(ctx, s.ddl, role, &s.Owner)
}

// SetComment sets the subscription's comment, "" removing it, mirrored onto
// Comment (not under WithScript).
func (s *Subscription) SetComment(ctx context.Context, text string) error {
	return commentObject(ctx, s.ddl, text, &s.Comment)
}

func (s *Subscription) ddl(verb string) (ddlObject, error) {
	if s.Name == "" {
		return ddlObject{}, invalidf("pgmo: %s subscription: no name", verb)
	}
	run := func(ctx context.Context, stmt string) error {
		_, err := s.srv.execIn(ctx, s.Database, stmt)
		return err
	}
	return ddlObject{keyword: "SUBSCRIPTION", name: pgsql.QuoteIdent(s.Name), run: run}, nil
}

// DropSubscriptionOptions are the options of a subscription's drop.
type DropSubscriptionOptions struct {
	// KeepSlot leaves the slot on the publisher, for one that cannot be
	// reached: the subscription is disabled and dissociated from its slot
	// (slot_name = NONE) first, three statements in all. A slot left keeps
	// the publisher's WAL until it is dropped there (DropReplicationSlot).
	KeepSlot bool
}

// Drop drops the subscription (DROP SUBSCRIPTION) and, unless
// opts.KeepSlot, its slot on the publisher, which has to answer; the server
// refuses that inside InTransaction. A KeepSlot drop that fails part-way
// leaves the subscription disabled.
func (s *Subscription) Drop(ctx context.Context, opts DropSubscriptionOptions) error {
	if opts.KeepSlot {
		if err := s.Disable(ctx); err != nil {
			return err
		}
		if err := s.Alter(ctx, SubscriptionOptions{SlotName: new("")}); err != nil {
			return err
		}
	}
	return dropObject(ctx, s.ddl, DropOptions{})
}

// Rename renames the subscription (ALTER SUBSCRIPTION … RENAME TO), mirrored
// onto Name (not under WithScript). Its slot keeps its name.
func (s *Subscription) Rename(ctx context.Context, newName string) error {
	return renameObject(ctx, s.ddl, newName, &s.Name)
}

// ------------------------------------------------------------
// Replication slots
// ------------------------------------------------------------

// DropReplicationSlot drops the slot name, physical or logical, of whichever
// database (pg_drop_replication_slot): what consumed it cannot continue. The
// server refuses one in use (55006), and any to a role that is neither a
// superuser nor has REPLICATION.
func (s *Server) DropReplicationSlot(ctx context.Context, name string) error {
	if name == "" {
		return invalidf("pgmo: drop replication slot: no name")
	}
	if _, err := s.exec(ctx, `SELECT pg_catalog.pg_drop_replication_slot($1)`, name); err != nil {
		return fmt.Errorf("pgmo: drop replication slot %q: %w", name, err)
	}
	return nil
}
