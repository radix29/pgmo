package pgmo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// A type holding its parent — an unexported `db *Database`, `server *Server` or
// `table *Table` field — exposes it as Database(), Server() or Table()
// (CLAUDE.md § Conventions), so a caller holding a *Rule can reach the database
// it came from without guessing which types allow it. That drifts one new type
// at a time, so the package is parsed (gosmo's test of the same name).
//
// Only the back-pointer is in scope. Catalog state stays an exported field, and
// a derivation stays a method; neither is checked here.

// parentAccessorExceptions lists types that deliberately do not expose their
// back-pointer, with the reason. Every exported type with the field exposes
// it, and an entry here is a claim that a caller holding the child must not
// be able to reach its parent.
var parentAccessorExceptions = map[string]string{
	"serverTx":        "unexported InTransaction state, never handed to a caller; the field is the identity txFrom matches, not a parent",
	"relationIndexes": "the index writes Table and MaterializedView share, never handed to a caller",
	"tableParts":      "what one render of a table's script read, never handed to a caller",
	"copyIndex":       "a partition's index while its script is rendered, never handed to a caller",
}

func TestEveryParentBackPointerHasItsAccessor(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	// typeName -> the accessor its field requires ("Database" or "Server").
	want := map[string]string{}
	// typeName -> the *T-returning zero-argument methods it declares.
	got := map[string]map[string]string{}

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", file, err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					if kind := backPointerKind(st); kind != "" {
						want[ts.Name.Name] = kind
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) == 0 {
					continue
				}
				recv := receiverType(d)
				if recv == "" || d.Type.Params.NumFields() != 0 {
					continue
				}
				if d.Type.Results == nil || len(d.Type.Results.List) != 1 {
					continue
				}
				star, ok := d.Type.Results.List[0].Type.(*ast.StarExpr)
				if !ok {
					continue
				}
				id, ok := star.X.(*ast.Ident)
				if !ok {
					continue
				}
				if got[recv] == nil {
					got[recv] = map[string]string{}
				}
				got[recv][d.Name.Name] = id.Name
			}
		}
	}

	if len(want) == 0 {
		t.Fatal("no back-pointer fields found — the scan below would pass vacuously")
	}

	used := map[string]bool{}
	for typ, kind := range want {
		if reason, ok := parentAccessorExceptions[typ]; ok {
			if reason == "" {
				t.Errorf("%s is in parentAccessorExceptions with no reason", typ)
			}
			used[typ] = true
			continue
		}
		if got[typ][kind] != kind {
			t.Errorf("%s holds a %s back-pointer but declares no %s() *%s — add the one-line accessor, or an entry in parentAccessorExceptions with a reason",
				typ, strings.ToLower(kind), kind, kind)
		}
	}
	for typ := range parentAccessorExceptions {
		if !used[typ] {
			t.Errorf("parentAccessorExceptions lists %s, which no longer holds a back-pointer field", typ)
		}
	}
}

// TestNoParentAccessorIsNamedDB keeps the accessor's name uniform: Database(),
// never DB(), a second name for the same thing.
func TestNoParentAccessorIsNamedDB(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", file, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "DB" {
				continue
			}
			if fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			recv := receiverType(fn)
			if recv == "" {
				continue
			}
			if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			star, ok := fn.Type.Results.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); ok && id.Name == "Database" {
				t.Errorf("%s.DB returns *Database: the back-pointer accessor is named Database() (%s)",
					recv, fset.Position(fn.Pos()))
			}
		}
	}
}

// backPointerKind reports "Database", "Server" or "Table" when st holds the
// corresponding unexported parent field, and "" otherwise.
func backPointerKind(st *ast.StructType) string {
	for _, field := range st.Fields.List {
		star, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		id, ok := star.X.(*ast.Ident)
		if !ok || (id.Name != "Database" && id.Name != "Server" && id.Name != "Table") {
			continue
		}
		for _, name := range field.Names {
			if name.Name == "db" && id.Name == "Database" {
				return "Database"
			}
			if name.Name == "server" && id.Name == "Server" {
				return "Server"
			}
			if name.Name == "table" && id.Name == "Table" {
				return "Table"
			}
		}
	}
	return ""
}

// receiverType names fn's receiver type without the star, or "" when it is
// not a plain named type.
func receiverType(fn *ast.FuncDecl) string {
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
