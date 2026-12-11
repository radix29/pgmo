package pgmo

// stat_statements.go is pg_stat_statements: the per-statement execution
// counters an extension keeps, PostgreSQL's nearest thing to SQL Server's
// Query Store (gosmo's QueryStore, TopResourceQueries). P6.3.
//
// It needs two things, and either can be missing:
//
//   - the module loaded at server start (shared_preload_libraries): it
//     takes its shared memory then, and only then defines its settings, so
//     pg_stat_statements.max existing as an integer setting is the test —
//     one any role may make, where shared_preload_libraries itself is
//     readable only by superusers and pg_read_all_settings. A placeholder
//     set in postgresql.conf without the module is a string, not an integer.
//   - CREATE EXTENSION in the database read from, which creates the view and
//     functions there (in whatever schema it was created in). The counters
//     are cluster-wide — one shared table for every database's statements —
//     so any one database with the extension reads them all.
//
// Database.StatStatements reads both, with the settings that shape what is
// counted, into a StatStatements handle; Top lists the statements and Reset
// clears them. Their columns follow the extension's installed version, not
// the server's (extensionAtLeast): 1.8 and later are read, 1.10 on 15 and
// 16 by default, 1.11 on 17, 1.12 on 18.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo/pgsql"
)

// statStatementsMinimum is the oldest pg_stat_statements read: 1.8 renamed
// the time columns (total_time → total_exec_time) and added planning and
// WAL counters. Older ones survive only through pg_upgrade, and ALTER
// EXTENSION pg_stat_statements UPDATE brings them up.
const statStatementsMinimum = "1.8"

// StatStatements is pg_stat_statements as one database sees it: whether it
// can be read there (Available), and the settings that decide what it
// counts. Read it with Database.StatStatements; StatStatementsRef is the
// lookup-free handle, enough for Reset.
type StatStatements struct {
	db     *Database
	loaded bool

	// Installed reports the extension created in this database; Schema is
	// the schema holding its view and functions, Version the installed
	// version (extversion) — what the columns read follow.
	Installed       bool
	Schema, Version string

	// Preloaded reports the module loaded at server start
	// (shared_preload_libraries). Without it there are no counters, in any
	// database.
	Preloaded bool

	// Max is how many distinct statements are kept (pg_stat_statements.max);
	// the least executed are deallocated beyond it. Track is which
	// statements are counted: "top" (sent by the client), "all" (nested
	// ones too, inside functions) or "none". TrackUtility reports utility
	// commands (DDL, …) counted, TrackPlanning planning counted. All zero
	// unless Preloaded.
	Max                         int
	Track                       string
	TrackUtility, TrackPlanning bool

	// ComputeQueryID is the server's compute_query_id: "auto" (on, since the
	// module asks for it), "on", "off" (then nothing is counted) or
	// "regress".
	ComputeQueryID string

	// DatabaseOID is the database's OID, for Top's DatabaseOID filter
	// (a DatabaseRef carries none).
	DatabaseOID OID

	// CanReset reports the connected role may EXECUTE the extension's
	// pg_stat_statements_reset: a superuser, or a role granted it. False
	// unless Installed.
	CanReset bool

	// Deallocations are the times statements were evicted to stay within
	// Max, and StatsReset when every statement was last reset — from
	// pg_stat_statements_info (1.9 and later; zero before), and zero unless
	// Available.
	Deallocations int64
	StatsReset    time.Time
}

// Database returns the database the extension was read in.
func (p *StatStatements) Database() *Database { return p.db }

// StatStatementsRef returns a handle for pg_stat_statements created in
// schema of this database, without reading anything: Schema is set and
// every other field zero. It is enough for Reset; Top needs the version and
// refuses it (ErrHandleNotLoaded). It is not interchangeable with
// StatStatements.
func (d *Database) StatStatementsRef(schema string) *StatStatements {
	return &StatStatements{db: d, Schema: schema}
}

// Available is nil when the statements can be read here — the extension
// installed in this database, at 1.8 or later, and the module preloaded —
// and otherwise the refusal Top would return: ErrUnsupported for a missing
// extension or module (the message names which, and what to do),
// ErrUnsupportedVersion for an extension older than 1.8, ErrHandleNotLoaded
// for a StatStatementsRef.
func (p *StatStatements) Available() error {
	what := fmt.Sprintf("pgmo: read pg_stat_statements in database %q", p.db.Name)
	switch {
	case !p.loaded:
		return fmt.Errorf("%s: %w", what, ErrHandleNotLoaded)
	case !p.Installed:
		return unsupportedf("%s: the extension is not installed there (CREATE EXTENSION pg_stat_statements)", what)
	case !p.Preloaded:
		return unsupportedf("%s: the module is not loaded (add pg_stat_statements to shared_preload_libraries and restart the server)", what)
	case !extensionAtLeast(p.Version, "1.8"):
		return refusalf(ErrUnsupportedVersion, "%s: version %s is older than %s (ALTER EXTENSION pg_stat_statements UPDATE)", what, p.Version, statStatementsMinimum)
	}
	return nil
}

// statStatementsQuery reads the extension and the module's settings. The
// settings are pg_settings rows only when the module is loaded, and
// readable by any role; so is has_function_privilege on the reset function
// (any overload: 1.11 replaced the three-argument one).
const statStatementsQuery = `SELECT x.oid IS NOT NULL, COALESCE(n.nspname::pg_catalog.text, ''), COALESCE(x.extversion, ''),
	COALESCE(m.vartype = 'integer', false), COALESCE(m.setting, ''),
	COALESCE(t.setting, ''), COALESCE(u.setting = 'on', false), COALESCE(p.setting = 'on', false),
	pg_catalog.current_setting('compute_query_id'),
	(SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = pg_catalog.current_database()),
	COALESCE((SELECT pg_catalog.bool_or(pg_catalog.has_function_privilege(f.oid, 'EXECUTE'))
		FROM pg_catalog.pg_proc f
		WHERE f.proname = 'pg_stat_statements_reset' AND f.pronamespace = x.extnamespace), false)
FROM (SELECT 1) AS one
LEFT JOIN pg_catalog.pg_extension x ON x.extname = 'pg_stat_statements'
LEFT JOIN pg_catalog.pg_namespace n ON n.oid = x.extnamespace
LEFT JOIN pg_catalog.pg_settings m ON m.name = 'pg_stat_statements.max'
LEFT JOIN pg_catalog.pg_settings t ON t.name = 'pg_stat_statements.track'
LEFT JOIN pg_catalog.pg_settings u ON u.name = 'pg_stat_statements.track_utility'
LEFT JOIN pg_catalog.pg_settings p ON p.name = 'pg_stat_statements.track_planning'`

// StatStatements reads whether pg_stat_statements can be read in this
// database, and how it is set up. A missing extension or module is not an
// error here: it is what the result reports (Available). Any role may read
// it.
func (d *Database) StatStatements(ctx context.Context) (*StatStatements, error) {
	what := fmt.Sprintf("read pg_stat_statements setup in database %q", d.Name)
	q, err := d.server.onDatabase(ctx, d.Name)
	if err != nil {
		return nil, err
	}
	p := &StatStatements{db: d, loaded: true}
	var max string
	if err := queryRowScan(ctx, q, statStatementsQuery, nil,
		&p.Installed, &p.Schema, &p.Version, &p.Preloaded, &max,
		&p.Track, &p.TrackUtility, &p.TrackPlanning, &p.ComputeQueryID,
		&p.DatabaseOID, &p.CanReset); err != nil {
		return nil, wrapRead(what, err)
	}
	if p.Preloaded {
		if p.Max, err = strconv.Atoi(max); err != nil {
			return nil, fmt.Errorf("pgmo: %s: pg_stat_statements.max %q: %w", what, max, err)
		}
	}
	if p.Available() != nil || !extensionAtLeast(p.Version, "1.9") {
		return p, nil
	}
	var reset pgtype.Timestamptz
	if err := queryRowScan(ctx, q, `SELECT i.dealloc, i.stats_reset FROM `+
		pgsql.QualifiedName(p.Schema, "pg_stat_statements_info")+` i`, nil, &p.Deallocations, &reset); err != nil {
		return nil, wrapRead(what, err)
	}
	p.StatsReset = reset.Time
	return p, nil
}

// StatementOrder is what Top ranks the statements by, highest first.
type StatementOrder int

const (
	// StatementsByTotalTime ranks by the time spent executing and planning,
	// in all calls: the statements that cost the server most.
	StatementsByTotalTime StatementOrder = iota
	// StatementsByMeanTime ranks by the mean execution time per call: the
	// slowest statements.
	StatementsByMeanTime
	// StatementsByCalls ranks by the times executed.
	StatementsByCalls
	// StatementsByRows ranks by the rows retrieved or affected.
	StatementsByRows
	// StatementsBySharedBlocks ranks by the shared buffer blocks touched,
	// hit or read: the logical I/O.
	StatementsBySharedBlocks
	// StatementsBySharedBlocksRead ranks by the shared blocks read from
	// outside shared buffers: the physical I/O, or the OS cache's.
	StatementsBySharedBlocksRead
	// StatementsByTempBlocks ranks by the temporary file blocks read and
	// written: sorts and hashes spilling to disk.
	StatementsByTempBlocks
)

// statementOrderBy is each order's ORDER BY expression. The text is pgmo's
// own; nothing from the caller reaches it.
var statementOrderBy = map[StatementOrder]string{
	StatementsByTotalTime:        "s.total_exec_time + s.total_plan_time",
	StatementsByMeanTime:         "s.mean_exec_time",
	StatementsByCalls:            "s.calls",
	StatementsByRows:             "s.rows",
	StatementsBySharedBlocks:     "s.shared_blks_hit + s.shared_blks_read",
	StatementsBySharedBlocksRead: "s.shared_blks_read",
	StatementsByTempBlocks:       "s.temp_blks_read + s.temp_blks_written",
}

// TopStatementsOptions shape Top. The zero value lists every statement, by
// total time.
type TopStatementsOptions struct {
	// OrderBy is the ranking; Limit, when positive, keeps that many.
	OrderBy StatementOrder
	Limit   int

	// DatabaseOID, RoleOID and QueryID, when not zero, keep the statements
	// of that database, of that role, or with that query id.
	DatabaseOID, RoleOID OID
	QueryID              int64

	// TopLevelOnly leaves out statements run inside a function or
	// procedure (counted when Track is "all"). It needs 1.9 or later.
	TopLevelOnly bool

	// OmitText leaves Query empty and skips reading the query texts, which
	// the server keeps in a file and rereads whole on each call: a poller
	// that already holds the texts by QueryID should set it.
	OmitText bool
}

// StatementStats is one statement's counters in pg_stat_statements: the
// statements of one role in one database with one query id (and, from 1.9,
// one nesting level) are one entry. Every count and time grows from
// StatsSince; the caller differences two reads for rates, as with the
// cumulative statistics (cumulative_stats.go). Times are the server's
// milliseconds as a time.Duration. A field the installed version lacks is
// zero, and says which version it needs.
type StatementStats struct {
	// RoleOID and Role are the role that ran it (Role empty for a role
	// dropped since); DatabaseOID and Database where.
	RoleOID     OID
	Role        string
	DatabaseOID OID
	Database    string

	// TopLevel reports a statement the client sent, rather than one run
	// inside a function. Before 1.9 every statement reads as top level.
	TopLevel bool

	// QueryID is the normalized statement's id (the same as
	// Session.QueryID); Query its text, constants replaced by $1, $2, …
	// Query is empty with OmitText.
	QueryID int64
	Query   string

	// DetailsHidden reports a statement of another role, whose text and
	// query id the server withholds from a role without that role's
	// privileges or pg_read_all_stats: QueryID 0 and Query empty, the
	// counters still shown.
	DetailsHidden bool

	// Plans are the times it was planned (counted with TrackPlanning),
	// and the planning times.
	Plans                                                                 int64
	TotalPlanTime, MinPlanTime, MaxPlanTime, MeanPlanTime, StddevPlanTime time.Duration

	// Calls are the times it was executed, and the execution times; Rows the
	// rows retrieved or affected, in all.
	Calls                                                                 int64
	TotalExecTime, MinExecTime, MaxExecTime, MeanExecTime, StddevExecTime time.Duration
	Rows                                                                  int64

	// Buffer blocks: shared (tables and indexes) hit in shared buffers,
	// read, dirtied and written; local (temporary tables) the same;
	// temporary files' read and written.
	SharedBlocksHit, SharedBlocksRead, SharedBlocksDirtied, SharedBlocksWritten int64
	LocalBlocksHit, LocalBlocksRead, LocalBlocksDirtied, LocalBlocksWritten     int64
	TempBlocksRead, TempBlocksWritten                                           int64

	// Block I/O times (track_io_timing): shared blocks' (blk_read_time and
	// blk_write_time before 1.11, which counted local blocks with them),
	// local blocks' (1.11), temporary files' (1.10).
	SharedBlockReadTime, SharedBlockWriteTime time.Duration
	LocalBlockReadTime, LocalBlockWriteTime   time.Duration
	TempBlockReadTime, TempBlockWriteTime     time.Duration

	// WAL generated: records, full-page images, bytes, and the times the
	// WAL buffers were full (1.12).
	WALRecords, WALFullPageImages, WALBytes, WALBuffersFull int64

	// JIT compilation (1.10): functions compiled and the time to generate
	// them, inlining, optimization and emission counts and times, and (1.11)
	// tuple deforming.
	JITFunctions         int64
	JITGenerationTime    time.Duration
	JITInliningCount     int64
	JITInliningTime      time.Duration
	JITOptimizationCount int64
	JITOptimizationTime  time.Duration
	JITEmissionCount     int64
	JITEmissionTime      time.Duration
	JITDeformCount       int64
	JITDeformTime        time.Duration

	// ParallelWorkersToLaunch and ParallelWorkersLaunched are the parallel
	// workers planned and launched (1.12).
	ParallelWorkersToLaunch, ParallelWorkersLaunched int64

	// StatsSince is when this entry began counting, MinMaxStatsSince when
	// its minimum and maximum times did (Reset with MinMaxOnly); 1.11, zero
	// before. SampledAt is the server's time of the read.
	StatsSince, MinMaxStatsSince, SampledAt time.Time
}

// sqlIf is a, when cond, and b otherwise: one column of a select list
// whose presence depends on the extension's version.
func sqlIf(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

// statementStatsSelect is Top's select list and FROM on extension version v
// installed in schema; $1 is showtext. Every column is the function's (not
// the view's, which cannot skip the texts), COALESCEd where a hidden or
// absent value is NULL.
func statementStatsSelect(schema, v string) string {
	return `SELECT s.userid, COALESCE(r.rolname::pg_catalog.text, ''), s.dbid, COALESCE(d.datname::pg_catalog.text, ''),
	` + sqlIf(extensionAtLeast(v, "1.9"), "s.toplevel", "true") + `, COALESCE(s.queryid, 0), COALESCE(s.query, ''), s.queryid IS NULL,
	s.plans, s.total_plan_time, s.min_plan_time, s.max_plan_time, s.mean_plan_time, s.stddev_plan_time,
	s.calls, s.total_exec_time, s.min_exec_time, s.max_exec_time, s.mean_exec_time, s.stddev_exec_time, s.rows,
	s.shared_blks_hit, s.shared_blks_read, s.shared_blks_dirtied, s.shared_blks_written,
	s.local_blks_hit, s.local_blks_read, s.local_blks_dirtied, s.local_blks_written,
	s.temp_blks_read, s.temp_blks_written,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.shared_blk_read_time", "s.blk_read_time") + `,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.shared_blk_write_time", "s.blk_write_time") + `,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.local_blk_read_time", "0::double precision") + `,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.local_blk_write_time", "0::double precision") + `,
	` + sqlIf(extensionAtLeast(v, "1.10"), "s.temp_blk_read_time", "0::double precision") + `,
	` + sqlIf(extensionAtLeast(v, "1.10"), "s.temp_blk_write_time", "0::double precision") + `,
	s.wal_records, s.wal_fpi, s.wal_bytes::bigint,
	` + sqlIf(extensionAtLeast(v, "1.12"), "s.wal_buffers_full", "0::bigint") + `,
	` + sqlIf(extensionAtLeast(v, "1.10"), `s.jit_functions, s.jit_generation_time, s.jit_inlining_count, s.jit_inlining_time,
	s.jit_optimization_count, s.jit_optimization_time, s.jit_emission_count, s.jit_emission_time`,
		`0::bigint, 0::double precision, 0::bigint, 0::double precision,
	0::bigint, 0::double precision, 0::bigint, 0::double precision`) + `,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.jit_deform_count, s.jit_deform_time", "0::bigint, 0::double precision") + `,
	` + sqlIf(extensionAtLeast(v, "1.12"), "s.parallel_workers_to_launch, s.parallel_workers_launched", "0::bigint, 0::bigint") + `,
	` + sqlIf(extensionAtLeast(v, "1.11"), "s.stats_since, s.minmax_stats_since", "NULL::pg_catalog.timestamptz, NULL::pg_catalog.timestamptz") + `,
	pg_catalog.statement_timestamp()
FROM ` + pgsql.QualifiedName(schema, "pg_stat_statements") + `($1) s
LEFT JOIN pg_catalog.pg_roles r ON r.oid = s.userid
LEFT JOIN pg_catalog.pg_database d ON d.oid = s.dbid
WHERE true`
}

// Top lists the statements pg_stat_statements holds — every database's,
// unless opts narrows them — ranked by opts.OrderBy, ties by query id. It
// is refused, before anything is sent, for what Available reports, for an
// unknown order or a negative limit (ErrInvalidRequest), and for
// TopLevelOnly before 1.9 (ErrUnsupportedVersion).
func (p *StatStatements) Top(ctx context.Context, opts TopStatementsOptions) ([]*StatementStats, error) {
	what := fmt.Sprintf("read pg_stat_statements in database %q", p.db.Name)
	if err := p.Available(); err != nil {
		return nil, err
	}
	order, ok := statementOrderBy[opts.OrderBy]
	switch {
	case !ok:
		return nil, invalidf("pgmo: %s: unrecognized statement order %d", what, opts.OrderBy)
	case opts.Limit < 0:
		return nil, invalidf("pgmo: %s: the limit %d is negative", what, opts.Limit)
	case opts.TopLevelOnly && !extensionAtLeast(p.Version, "1.9"):
		return nil, refusalf(ErrUnsupportedVersion, "pgmo: %s: telling top-level statements apart needs version 1.9; it is %s", what, p.Version)
	}
	var b strings.Builder
	b.WriteString(statementStatsSelect(p.Schema, p.Version))
	args := []any{!opts.OmitText}
	where := func(cond string, arg any) {
		args = append(args, arg)
		fmt.Fprintf(&b, " AND %s = $%d", cond, len(args))
	}
	if opts.DatabaseOID != 0 {
		where("s.dbid", opts.DatabaseOID)
	}
	if opts.RoleOID != 0 {
		where("s.userid", opts.RoleOID)
	}
	if opts.QueryID != 0 {
		where("s.queryid", opts.QueryID)
	}
	if opts.TopLevelOnly {
		b.WriteString(" AND s.toplevel")
	}
	fmt.Fprintf(&b, "\nORDER BY %s DESC, s.queryid", order)
	if opts.Limit > 0 {
		args = append(args, opts.Limit)
		fmt.Fprintf(&b, "\nLIMIT $%d", len(args))
	}
	q, err := p.db.server.onDatabase(ctx, p.db.Name)
	if err != nil {
		return nil, err
	}
	return scanRows(ctx, q, what, scanStatementStats, b.String(), args...)
}

func scanStatementStats(scan func(...any) error) (*StatementStats, error) {
	var (
		st                                             StatementStats
		tPlan, minPlan, maxPlan, meanPlan, sdPlan      float64
		tExec, minExec, maxExec, meanExec, sdExec      float64
		sharedR, sharedW, localR, localW, tempR, tempW float64
		jitGen, jitInl, jitOpt, jitEmit, jitDeform     float64
		since, minmaxSince, sampled                    pgtype.Timestamptz
	)
	if err := scan(&st.RoleOID, &st.Role, &st.DatabaseOID, &st.Database,
		&st.TopLevel, &st.QueryID, &st.Query, &st.DetailsHidden,
		&st.Plans, &tPlan, &minPlan, &maxPlan, &meanPlan, &sdPlan,
		&st.Calls, &tExec, &minExec, &maxExec, &meanExec, &sdExec, &st.Rows,
		&st.SharedBlocksHit, &st.SharedBlocksRead, &st.SharedBlocksDirtied, &st.SharedBlocksWritten,
		&st.LocalBlocksHit, &st.LocalBlocksRead, &st.LocalBlocksDirtied, &st.LocalBlocksWritten,
		&st.TempBlocksRead, &st.TempBlocksWritten,
		&sharedR, &sharedW, &localR, &localW, &tempR, &tempW,
		&st.WALRecords, &st.WALFullPageImages, &st.WALBytes, &st.WALBuffersFull,
		&st.JITFunctions, &jitGen, &st.JITInliningCount, &jitInl,
		&st.JITOptimizationCount, &jitOpt, &st.JITEmissionCount, &jitEmit,
		&st.JITDeformCount, &jitDeform,
		&st.ParallelWorkersToLaunch, &st.ParallelWorkersLaunched,
		&since, &minmaxSince, &sampled); err != nil {
		return nil, err
	}
	if st.DetailsHidden {
		st.Query = "" // the server's "<insufficient privilege>", which is no query
	}
	st.TotalPlanTime, st.MinPlanTime, st.MaxPlanTime = msDuration(tPlan), msDuration(minPlan), msDuration(maxPlan)
	st.MeanPlanTime, st.StddevPlanTime = msDuration(meanPlan), msDuration(sdPlan)
	st.TotalExecTime, st.MinExecTime, st.MaxExecTime = msDuration(tExec), msDuration(minExec), msDuration(maxExec)
	st.MeanExecTime, st.StddevExecTime = msDuration(meanExec), msDuration(sdExec)
	st.SharedBlockReadTime, st.SharedBlockWriteTime = msDuration(sharedR), msDuration(sharedW)
	st.LocalBlockReadTime, st.LocalBlockWriteTime = msDuration(localR), msDuration(localW)
	st.TempBlockReadTime, st.TempBlockWriteTime = msDuration(tempR), msDuration(tempW)
	st.JITGenerationTime, st.JITInliningTime, st.JITOptimizationTime = msDuration(jitGen), msDuration(jitInl), msDuration(jitOpt)
	st.JITEmissionTime, st.JITDeformTime = msDuration(jitEmit), msDuration(jitDeform)
	st.StatsSince, st.MinMaxStatsSince, st.SampledAt = since.Time, minmaxSince.Time, sampled.Time
	return &st, nil
}

// StatementReset narrows Reset. The zero value resets every statement.
type StatementReset struct {
	// RoleOID, DatabaseOID and QueryID, when not zero, reset only the
	// statements of that role, of that database, with that query id —
	// together, the ones matching all that are set.
	RoleOID, DatabaseOID OID
	QueryID              int64

	// MinMaxOnly resets only the minimum and maximum planning and execution
	// times (MinMaxStatsSince), leaving the counts. It needs 1.11.
	MinMaxOnly bool
}

// Reset clears pg_stat_statements' counters (pg_stat_statements_reset) —
// the statements r selects, of every database: the counters are the
// cluster's, though the function is called in this one. Resetting every
// statement also sets StatsReset and Deallocations back.
//
// Only a superuser may, unless EXECUTE on the function was granted
// (IsPermissionDenied otherwise). It needs only Schema, so a
// StatStatementsRef serves; MinMaxOnly is refused with ErrUnsupportedVersion
// on a handle read at a version before 1.11 (a Ref's unread version
// counts as new enough). Under WithScript the statement is captured.
func (p *StatStatements) Reset(ctx context.Context, r StatementReset) error {
	what := fmt.Sprintf("reset pg_stat_statements in database %q", p.db.Name)
	switch {
	case p.Schema == "":
		return invalidf("pgmo: %s: the extension's schema is not known (read it with StatStatements, or name it in StatStatementsRef)", what)
	case r.MinMaxOnly && !extensionAtLeast(p.Version, "1.11"):
		return refusalf(ErrUnsupportedVersion, "pgmo: %s: MinMaxOnly needs version 1.11; it is %s", what, p.Version)
	}
	fn := pgsql.QualifiedName(p.Schema, "pg_stat_statements_reset")
	stmt := `SELECT ` + fn + `($1::pg_catalog.oid, $2::pg_catalog.oid, $3::bigint)`
	args := []any{uint32(r.RoleOID), uint32(r.DatabaseOID), r.QueryID}
	if r.MinMaxOnly {
		stmt = `SELECT ` + fn + `($1::pg_catalog.oid, $2::pg_catalog.oid, $3::bigint, true)`
	}
	if _, err := p.db.server.execIn(ctx, p.db.Name, stmt, args...); err != nil {
		return fmt.Errorf("pgmo: %s: %w", what, err)
	}
	return nil
}
