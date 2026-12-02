package pgmo

import (
	"errors"
	"io"
	"iter"
	"strings"
	"testing"
)

// The option list each direction sends, exactly, and the refusals of
// options that do not fit it or the format.
func TestCopyOptionsClause(t *testing.T) {
	null, empty := `\N`, ""
	for _, c := range []struct {
		name string
		dir  copyDirection
		o    CopyOptions
		want string
	}{
		{"none", copyLoad, CopyOptions{}, ""},
		{"text", copyExport, CopyOptions{Format: CopyText, Header: true, Delimiter: "|", Null: &null, Encoding: "LATIN1"},
			` (FORMAT text, HEADER true, DELIMITER '|', NULL E'\\N', ENCODING 'LATIN1')`},
		{"csv load", copyLoad, CopyOptions{Format: CopyCSV, Header: true, Null: &empty, Quote: `'`, Escape: `\`,
			ForceNotNull: []string{"a", `B"`}, ForceNull: []string{"c"}, Freeze: true},
			` (FORMAT csv, HEADER true, NULL '', QUOTE '''', ESCAPE E'\\', FORCE_NOT_NULL (a, "B"""), FORCE_NULL (c), FREEZE true)`},
		{"csv export", copyExport, CopyOptions{Format: CopyCSV, ForceQuote: []string{"a"}}, ` (FORMAT csv, FORCE_QUOTE (a))`},
		{"csv export, all quoted", copyExport, CopyOptions{Format: CopyCSV, ForceQuoteAll: true}, ` (FORMAT csv, FORCE_QUOTE *)`},
		{"binary", copyExport, CopyOptions{Format: CopyBinary}, ` (FORMAT binary)`},
	} {
		got, err := c.o.clause(c.dir, "op")
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v\nwant %q", c.name, got, err, c.want)
		}
	}

	for _, c := range []struct {
		name string
		dir  copyDirection
		o    CopyOptions
		want string
	}{
		{"unknown format", copyLoad, CopyOptions{Format: "xml"}, "unknown Format"},
		{"binary header", copyLoad, CopyOptions{Format: CopyBinary, Header: true}, "not for the binary format"},
		{"quote without csv", copyLoad, CopyOptions{Quote: `"`}, "need Format csv"},
		{"force quote on a load", copyLoad, CopyOptions{Format: CopyCSV, ForceQuoteAll: true}, "ForceQuote is for an export"},
		{"freeze on an export", copyExport, CopyOptions{Freeze: true}, "for a load, not an export"},
		{"force null on an export", copyExport, CopyOptions{Format: CopyCSV, ForceNull: []string{"a"}}, "for a load, not an export"},
		{"both force quotes", copyExport, CopyOptions{Format: CopyCSV, ForceQuote: []string{"a"}, ForceQuoteAll: true}, "one or the other"},
	} {
		_, err := c.o.clause(c.dir, "op")
		if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want ErrInvalidRequest with %q", c.name, err, c.want)
		}
	}
}

// The statement inside COPY's parentheses ends before its terminator, a
// semicolon in a literal, a quoted name or a comment not counting.
func TestFirstStatement(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT 1":                       "SELECT 1",
		"SELECT 1;":                      "SELECT 1",
		"SELECT ';' AS \"a;b\" ; -- end": "SELECT ';' AS \"a;b\" ",
		"SELECT 1 -- x;\n;":              "SELECT 1 -- x;\n",
		"SELECT $$;$$ /* ; */;":          "SELECT $$;$$ /* ; */",
	} {
		if got := firstStatement(in); got != want {
			t.Errorf("firstStatement(%q) = %q, want %q", in, got, want)
		}
	}
}

// COPY text escapes what would end a field or a row, and the backslash.
func TestCopyTextField(t *testing.T) {
	got := string(copyTextField(nil, "a\tb\nc\rd\\e\\N"))
	if want := `a\tb\nc\rd\\e\\N`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The row reader turns rows into COPY text lines, NULL as \N, and stops at
// the first failure with the row it was on.
func TestCopyRowReader(t *testing.T) {
	cols := []CopyColumn{{Name: "a", BaseTypeOID: 23}, {Name: "b", BaseTypeOID: 25}}
	read := func(rows iter.Seq2[[]any, error]) (string, error) {
		next, stop := iter.Pull2(rows)
		defer stop()
		r := &copyRowReader{next: next, cols: cols, op: "op"}
		b, err := io.ReadAll(r)
		if cerr := r.close(); cerr != err && err != nil {
			t.Errorf("close returned %v, Read %v", cerr, err)
		}
		return string(b), err
	}

	got, err := read(SliceRows([][]any{{1, "x\ty"}, {nil, nil}, {int64(-3), 4}}))
	if want := "1\tx\\ty\n\\N\t\\N\n-3\t4\n"; err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}

	_, err = read(SliceRows([][]any{{1, "a"}, {2.5, "b"}}))
	var ve *CopyValueError
	if !errors.As(err, &ve) || ve.Row != 2 || ve.Column != "a" || !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("a fraction for an integer: %v", err)
	}

	_, err = read(SliceRows([][]any{{1}}))
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "row 1 has 1 values, want 2") {
		t.Errorf("a short row: %v", err)
	}

	boom := errors.New("boom")
	_, err = read(func(yield func([]any, error) bool) {
		if yield([]any{1, "a"}, nil) {
			yield(nil, boom)
		}
	})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "reading row 2") {
		t.Errorf("a source error: %v", err)
	}

	// After close, nothing is read: pgconn may Read once more after it
	// returned, and the iterator is stopped then.
	next, stop := iter.Pull2(SliceRows([][]any{{1, "a"}}))
	defer stop()
	r := &copyRowReader{next: next, cols: cols, op: "op"}
	if err := r.close(); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(make([]byte, 10)); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Read after close: %d, %v", n, err)
	}
}
