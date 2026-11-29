package pgmo

import (
	"strings"
	"testing"
)

// statStatementsVersions are the extension versions Top reads: 1.8 to the
// newest a supported server ships.
var statStatementsVersions = []string{"1.8", "1.9", "1.10", "1.11", "1.12"}

// The extension-gated select names a pg_stat_statements column exactly
// where the inventory (extensionGates, checked against the lab's installed
// versions by TestLiveVersionGatesMatchTheServer) says the version has it,
// and selects as many expressions at every version — the golden machinery's
// two checks, for a builder keyed by the extension's version rather than
// the server's.
func TestStatementStatsSelectAgreesWithTheExtensionInventory(t *testing.T) {
	checked := 0
	for _, g := range extensionGates {
		if g.extension != "pg_stat_statements" || g.relation != "pg_stat_statements" {
			continue
		}
		if g.until == "" && !extensionAtLeast(g.since, "1.9") {
			continue // 1.8 or older: read unconditionally, since Top refuses older
		}
		checked++
		for _, v := range statStatementsVersions {
			named := namesColumn(statementStatsSelect("public", v), g.column)
			if want := extensionGateExpected(g, v); named != want {
				t.Errorf("version %s names %s = %v, want %v (inventory: since %q, until %q)", v, g.column, named, want, g.since, g.until)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no gated pg_stat_statements column checked")
	}
	want := -1
	for _, v := range statStatementsVersions {
		exprs, err := selectExprs(statementStatsSelect("public", v))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if want == -1 {
			want = len(exprs)
		} else if len(exprs) != want {
			t.Errorf("version %s selects %d expressions, %s %d — a Scan arity error", v, len(exprs), statStatementsVersions[0], want)
		}
	}
}

// The extension's schema is quoted where it is named.
func TestStatementStatsSelectQuotesTheSchema(t *testing.T) {
	if sql := statementStatsSelect(`My "x"`, "1.12"); !strings.Contains(sql, `FROM "My ""x""".pg_stat_statements($1) s`) {
		t.Errorf("schema not quoted:\n%s", sql)
	}
}
