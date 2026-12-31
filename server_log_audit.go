package pgmo

// server_log_audit.go decodes the records the pgaudit extension writes to the
// server log: an entry each, whose message is "AUDIT: " and a CSV record. Its
// counterpart in gosmo reads SQL Server's audit files.

import (
	"encoding/csv"
	"strconv"
	"strings"
)

// auditMessage starts a pgaudit record; the extension does not translate it.
const auditMessage = "AUDIT: "

// The kinds of audit record (AuditRecord.Type).
const (
	// AuditSession is a statement of a class pgaudit.log lists.
	AuditSession = "SESSION"
	// AuditObject is a relation read or written that pgaudit.role holds the
	// privilege for.
	AuditObject = "OBJECT"
)

// AuditRecord is one pgaudit record. Who, where and when are the entry's own
// (LogEntry).
type AuditRecord struct {
	// Type is AuditSession or AuditObject.
	Type string
	// StatementID numbers the statement within its session, SubstatementID a
	// statement run inside it (a function's), both from 1.
	StatementID, SubstatementID int64
	// Class is what pgaudit.log would list: READ, WRITE, FUNCTION, ROLE, DDL
	// or MISC. Command is the statement's kind ("SELECT", "ALTER TABLE").
	Class, Command string
	// ObjectType and ObjectName are the object's ("TABLE", "public.orders"),
	// for DDL and an object record, or any with pgaudit.log_relation on.
	ObjectType, ObjectName string
	// Statement is the statement, and Parameters its parameters as CSV.
	// pgaudit writes "<not logged>", "<previously logged>" or "<none>" for
	// one its settings, or the statement, leave out.
	Statement, Parameters string
	// Rows is the rows the statement read or changed, and HasRows whether it
	// was logged (pgaudit.log_rows).
	Rows    int64
	HasRows bool
}

// Audit is the pgaudit record e holds, and whether it holds one: not for an
// entry of the server's own, nor a record cut short.
func (e *LogEntry) Audit() (*AuditRecord, bool) {
	text, ok := strings.CutPrefix(e.Message, auditMessage)
	if !ok {
		return nil, false
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	f, err := r.Read()
	if err != nil || len(f) < 9 || (f[0] != AuditSession && f[0] != AuditObject) {
		return nil, false
	}
	a := &AuditRecord{Type: f[0], StatementID: atoi64Log(f[1]), SubstatementID: atoi64Log(f[2]),
		Class: f[3], Command: f[4], ObjectType: f[5], ObjectName: f[6], Statement: f[7], Parameters: f[8]}
	if len(f) > 9 {
		n, err := strconv.ParseInt(f[9], 10, 64)
		a.Rows, a.HasRows = n, err == nil
	}
	return a, true
}
