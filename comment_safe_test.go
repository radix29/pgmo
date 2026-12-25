package pgmo

import (
	"strings"
	"testing"

	"github.com/radix29/pgmo/pgsql"
)

// hostileNames each try to leave the comment a script puts them in: a line
// break ends a -- comment, "*/" ends a /* */ one early, and "/*" opens a
// nested one — PostgreSQL's block comments nest — that swallows the rest of
// the script. EVIL marks the text that would then run as SQL.
var hostileNames = []string{
	"a*/EVIL/*b",
	"a*/*/EVIL",
	"a/*b",
	"a/*/EVIL",
	"a\nEVIL",
	"a\r\nEVIL --x",
	"a\rEVIL --x", // PostgreSQL ends a -- comment at a bare CR too
}

// codeOnly is script with every comment, literal and quoted identifier
// removed, as the server's lexer splits it (pgsql.Spans): what is left is
// what would run as SQL keywords and bare names.
func codeOnly(script string) string {
	var sb strings.Builder
	for sp := range pgsql.Spans(script) {
		if sp.Kind == pgsql.SpanCode {
			sb.WriteString(script[sp.Start:sp.End])
		} else {
			sb.WriteByte(' ')
		}
	}
	return sb.String()
}

// TestScriptCommentsContainHostileNames scripts objects with hostile names
// through every site that writes a name or a server-rendered description
// into a comment, and checks the script still lexes as its author meant: no
// EVIL outside a comment, literal or quoted identifier, and nothing left
// open at the end — SURVIVE, appended after the script, must still be code.
func TestScriptCommentsContainHostileNames(t *testing.T) {
	sc := &Scripter{db: &Database{Name: "d"}, opts: DefaultScriptOptions()}
	bare := DefaultScriptOptions()
	bare.SchemaQualify = false
	sites := map[string]func(n string) string{
		"note": func(n string) string {
			var s scriptText
			s.notef("about %s", n)
			s.add("SELECT 1")
			return s.String()
		},
		"extension member": func(n string) string {
			s, _ := sc.opts.member("table "+n, Origin{Extension: n})
			return s
		},
		"identity sequence": func(n string) string {
			s, err := sc.sequenceScript(&Sequence{Schema: n, Name: n, Identity: true,
				OwnedBy: ObjectName{n, n}, OwnedByColumn: n}, false)
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"identity sequence, unqualified": func(n string) string {
			s, err := (&Scripter{db: sc.db, opts: bare}).sequenceScript(&Sequence{Schema: n, Name: n, Identity: true,
				OwnedBy: ObjectName{n, n}, OwnedByColumn: n}, false)
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"multirange": func(n string) string {
			s, err := sc.typeScript(&Type{Schema: n, Name: n, Kind: TypeMultirange, Range: ObjectName{n, n}})
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		"multi-database collector": func(n string) string {
			c := &ScriptCollector{entries: []ScriptEntry{{Database: n, SQL: "S1"}, {Database: "other", SQL: "S2"}}}
			return c.String()
		},
		"database objects warning a caller built": func(n string) string {
			return (&DatabaseObjectScript{Warnings: []string{"dependency loop broken: " + n}}).String()
		},
		"database objects dependency loop warning": func(n string) string {
			g := graphItems(spec{n + "1", 1}, spec{n + "2", 1})
			g.add(0, 1, nil)
			g.add(1, 0, nil)
			_, warnings := g.sort(noDetach)
			// Warnings are comment-safe themselves, not only once String
			// writes them: a caller may show them its own way.
			var sb strings.Builder
			for _, w := range warnings {
				sb.WriteString("-- ")
				sb.WriteString(w)
				sb.WriteString("\n")
			}
			return sb.String()
		},
		"database objects not scripted": func(n string) string {
			b := fakeScript()
			b.put(ObjectAddress{}, item(ScriptedType, rankType, n, n, n, "type "+n,
				func() (string, error) { return "", unsupportedf("pgmo: script type %s: no", n) }))
			order, _ := b.g.sort(noDetach)
			objs, err := b.script(order)
			if err != nil {
				t.Fatal(err)
			}
			return (&DatabaseObjectScript{Objects: objs}).String()
		},
		"database objects needing one not scripted": func(n string) string {
			b := fakeScript()
			a := b.put(ObjectAddress{}, item(ScriptedType, rankType, "s", "a", "a", "type s.a",
				func() (string, error) { return "", unsupportedf("pgmo: script type s.a: no") }))
			v := b.put(ObjectAddress{}, item(ScriptedView, rankView, n, n, n, "view "+n, statements("CREATE VIEW v")))
			b.g.add(v, a, nil)
			order, _ := b.g.sort(noDetach)
			objs, err := b.script(order)
			if err != nil {
				t.Fatal(err)
			}
			return (&DatabaseObjectScript{Objects: objs}).String()
		},
	}
	for site, script := range sites {
		for _, n := range hostileNames {
			s := script(n)
			if strings.Contains(n, "EVIL") && !strings.Contains(s, "EVIL") {
				t.Fatalf("%s: the name never reached the script:\n%s", site, s)
			}
			full := s + "\nSURVIVE"
			if c := codeOnly(full); strings.Contains(c, "EVIL") || !strings.Contains(c, "SURVIVE") {
				t.Errorf("%s, name %q: the comment does not contain it; code outside comments and quotes:\n%s\nscript:\n%s",
					site, n, c, s)
			}
		}
	}
}
