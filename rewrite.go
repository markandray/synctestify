package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	synctestPath = "testing/synctest"
	skipMarker   = "synctestify: skipped"
)

// testFile is one parsed _test.go file.
type testFile struct {
	path  string
	src   []byte
	fset  *token.FileSet
	ast   *ast.File
	tests []*testFunc

	testingName  string          // local name of the testing import
	testingSpec  *ast.ImportSpec // nil if testing isn't imported
	synctestName string          // local name of testing/synctest, if imported
}

// testFunc is a top-level test and the function bodies that would be moved
// into a synctest bubble: its own body, or the bodies of its subtests.
type testFunc struct {
	name   string
	file   *testFile
	line   int
	bodies []*testBody
	reason string // why it can't be rewritten; empty if it can
	bubble bool   // already uses synctest
}

// testBody is a function body whose only parameter is a *testing.T.
type testBody struct {
	block     *ast.BlockStmt
	param     string
	paramType string
}

func parseTestFile(path string) (*testFile, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseTestSource(path, src)
}

func parseTestSource(path string, src []byte) (*testFile, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	f := &testFile{path: path, src: src, fset: fset, ast: parsed}
	for _, spec := range parsed.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		switch p {
		case "testing":
			f.testingName, f.testingSpec = importName(spec, "testing"), spec
		case synctestPath:
			f.synctestName = importName(spec, "synctest")
		}
	}
	if f.testingSpec == nil {
		return f, nil
	}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || !isTestName(fn.Name.Name) {
			continue
		}
		if t := f.newTestFunc(fn); t != nil {
			f.tests = append(f.tests, t)
		}
	}
	return f, nil
}

func importName(spec *ast.ImportSpec, base string) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	return base
}

func isTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok || name == "TestMain" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}

func (f *testFile) newTestFunc(fn *ast.FuncDecl) *testFunc {
	param, paramType, ok := f.testingParam(fn.Type)
	if !ok {
		return nil
	}
	t := &testFunc{name: fn.Name.Name, file: f, line: f.fset.Position(fn.Pos()).Line}
	if f.synctestName != "" && usesPackage(fn.Body, f.synctestName) {
		t.bubble = true
		return t
	}
	switch {
	case param == "" || param == "_":
		t.reason = "its *testing.T parameter has no name"
	case f.synctestName == "_" || f.synctestName == ".":
		t.reason = "the file imports testing/synctest under a name that can't be used"
	default:
		bodies, named := f.subtests(fn.Body, param)
		switch {
		case len(bodies) > 0:
			t.bodies = bodies
		case named:
			t.reason = "its subtests are separate functions, which have to be converted by hand"
		default:
			t.bodies = []*testBody{{fn.Body, param, paramType}}
		}
	}
	return t
}

// testingParam reports the name and source text of ft's single *testing.T parameter.
func (f *testFile) testingParam(ft *ast.FuncType) (name, typ string, ok bool) {
	if ft.TypeParams != nil || len(ft.Params.List) != 1 || len(ft.Params.List[0].Names) > 1 {
		return "", "", false
	}
	field := ft.Params.List[0]
	star, isStar := field.Type.(*ast.StarExpr)
	if !isStar {
		return "", "", false
	}
	sel, isSel := star.X.(*ast.SelectorExpr)
	if !isSel || sel.Sel.Name != "T" {
		return "", "", false
	}
	if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != f.testingName {
		return "", "", false
	}
	if len(field.Names) == 1 {
		name = field.Names[0].Name
	}
	return name, string(f.src[f.offset(field.Type.Pos()):f.offset(field.Type.End())]), true
}

// subtests finds the innermost t.Run function literals in body. A bubble can't
// contain t.Run, so each subtest needs a bubble of its own. named reports
// whether some subtests are passed as something other than a literal.
func (f *testFile) subtests(body *ast.BlockStmt, param string) (bodies []*testBody, named bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Run" {
			return true
		}
		if recv, ok := sel.X.(*ast.Ident); !ok || recv.Name != param {
			return true
		}
		lit, ok := call.Args[1].(*ast.FuncLit)
		if !ok {
			named = true
			return true
		}
		name, typ, ok := f.testingParam(lit.Type)
		if !ok || name == "" || name == "_" {
			named = true
			return false
		}
		inner, innerNamed := f.subtests(lit.Body, name)
		switch {
		case len(inner) > 0:
			bodies = append(bodies, inner...)
		case !innerNamed && len(lit.Body.List) > 0:
			bodies = append(bodies, &testBody{lit.Body, name, typ})
		}
		named = named || innerNamed
		return false
	})
	return bodies, named
}

func usesPackage(n ast.Node, name string) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

func (f *testFile) offset(p token.Pos) int { return f.fset.Position(p).Offset }

type edit struct {
	start, end int
	text       string
}

// render returns the file with the given tests converted.
//
// With pretty set, the result is formatted and ready to save. Otherwise every
// line keeps its number, so failures seen while trying a conversion can be
// reported at their position in the original file.
func (f *testFile) render(tests []*testFunc, pretty bool) ([]byte, error) {
	name := f.synctestName
	var edits []edit
	if name == "" {
		name = "synctest"
		edits = append(edits, f.importEdit(pretty))
	}
	for _, t := range tests {
		for _, b := range t.bodies {
			edits = append(edits, f.wrap(b, name, pretty)...)
		}
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start < edits[j].start })

	var out []byte
	pos := 0
	for _, e := range edits {
		if e.start < pos {
			return nil, fmt.Errorf("%s: overlapping edits", f.path)
		}
		out = append(out, f.src[pos:e.start]...)
		out = append(out, e.text...)
		pos = e.end
	}
	out = append(out, f.src[pos:]...)
	if !pretty {
		return out, nil
	}
	return format.Source(out)
}

func (f *testFile) importEdit(pretty bool) edit {
	keyword := "import "
	for _, decl := range f.ast.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Lparen.IsValid() && gen.Pos() < f.testingSpec.Pos() && f.testingSpec.Pos() < gen.End() {
			keyword = ""
		}
	}
	text := keyword + strconv.Quote(synctestPath)
	at := f.offset(f.testingSpec.Path.End())
	if pretty {
		at = f.lineEnd(at)
		return edit{at, at, "\n" + text}
	}
	return edit{at, at, "; " + text}
}

// wrap moves b into a bubble. Calls to t.Parallel at its top level stay outside.
func (f *testFile) wrap(b *testBody, synctestName string, pretty bool) []edit {
	open := fmt.Sprintf("%s.Test(%s, func(%s %s) {", synctestName, b.param, b.param, b.paramType)
	if !pretty {
		// testing reports a test that skips itself inside a bubble as passed.
		open += fmt.Sprintf(" defer func() { if %[1]s.Skipped() { %[1]s.Log(%[2]q, %[1]s.Name()) } }();", b.param, skipMarker)
	}
	at := f.offset(b.block.Lbrace) + 1
	sep := " "
	var edits []edit
	for i, stmt := range b.block.List {
		if !isCall(stmt, b.param, "Parallel") {
			continue
		}
		start, end := f.offset(stmt.Pos()), f.offset(stmt.End())
		if i == 0 {
			at, sep = end, "; "
			continue
		}
		if pretty {
			start, end = f.wholeLines(start, end)
		}
		edits = append(edits, edit{start, end, ""})
		open = b.param + ".Parallel(); " + open
	}
	if pretty {
		at, sep = f.lineEnd(at), "\n"
		open = strings.ReplaceAll(open, "Parallel(); ", "Parallel()\n")
	}
	end := f.offset(b.block.Rbrace)
	closing := " })"
	if pretty {
		closing = "\n})\n"
		if strings.HasSuffix(strings.TrimRight(string(f.src[:end]), " \t"), "\n") {
			closing = "})\n"
		}
	}
	resume := at
	if pretty {
		resume = f.skipBlankLines(at)
	}
	return append(edits, edit{at, resume, sep + open}, edit{end, end, closing})
}

// skipBlankLines returns the end of the last blank line directly after the
// line that ends at off, or off if there is none.
func (f *testFile) skipBlankLines(off int) int {
	for i := off; i < len(f.src) && strings.ContainsRune(" \t\r\n", rune(f.src[i])); i++ {
		if f.src[i] == '\n' {
			off = i
		}
	}
	return off
}

// wholeLines extends a statement's range to its whole line, and the blank
// lines after it, if nothing else is on that line.
func (f *testFile) wholeLines(start, end int) (int, int) {
	before := strings.TrimRight(string(f.src[:start]), " \t")
	after := strings.TrimLeft(string(f.src[end:]), " \t\r")
	if !strings.HasSuffix(before, "\n") || !strings.HasPrefix(after, "\n") {
		return start, end
	}
	return len(before) - 1, f.skipBlankLines(end)
}

// lineEnd returns the end of the line at off if only a comment follows, or off.
func (f *testFile) lineEnd(off int) int {
	line, _, _ := strings.Cut(string(f.src[off:]), "\n")
	if rest := strings.TrimSpace(line); rest == "" || strings.HasPrefix(rest, "//") {
		return off + len(strings.TrimSuffix(line, "\r"))
	}
	return off
}

func isCall(stmt ast.Stmt, recv, method string) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != method {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == recv
}
