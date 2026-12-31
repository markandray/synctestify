package main

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func convertSource(t *testing.T, src string, pretty bool) string {
	t.Helper()
	f, err := parseTestSource("x_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var tests []*testFunc
	for _, fn := range f.tests {
		if fn.reason == "" && !fn.bubble {
			tests = append(tests, fn)
		}
	}
	out, err := f.render(tests, pretty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "x_test.go", out, 0); err != nil {
		t.Fatalf("result doesn't parse: %v\n%s", err, out)
	}
	return string(out)
}

func TestRender(t *testing.T) {
	for _, tt := range []struct{ name, src, want string }{
		{
			"single import and renamed package",
			"package x\n\nimport tt \"testing\"\n\nfunc TestA(x *tt.T) {\n\twork()\n}\n",
			"package x\n\nimport tt \"testing\"\nimport \"testing/synctest\"\n\nfunc TestA(x *tt.T) {\n\tsynctest.Test(x, func(x *tt.T) {\n\t\twork()\n\t})\n}\n",
		},
		{
			"synctest already imported under another name",
			"package x\n\nimport (\n\t\"testing\"\n\tst \"testing/synctest\"\n)\n\nfunc TestOld(t *testing.T) { st.Test(t, f) }\n\nfunc TestA(t *testing.T) {\n\twork()\n}\n",
			"package x\n\nimport (\n\t\"testing\"\n\tst \"testing/synctest\"\n)\n\nfunc TestOld(t *testing.T) { st.Test(t, f) }\n\nfunc TestA(t *testing.T) {\n\tst.Test(t, func(t *testing.T) {\n\t\twork()\n\t})\n}\n",
		},
		{
			"parallel stays outside, comments stay in place",
			"package x\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tt.Parallel() // why\n\n\t// step\n\twork() // done\n\t// end\n}\n",
			"package x\n\nimport \"testing\"\nimport \"testing/synctest\"\n\nfunc TestA(t *testing.T) {\n\tt.Parallel() // why\n\tsynctest.Test(t, func(t *testing.T) {\n\t\t// step\n\t\twork() // done\n\t\t// end\n\t})\n}\n",
		},
		{
			"late parallel moves out",
			"package x\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\ta := 1\n\tt.Parallel()\n\n\twork(a)\n}\n",
			"package x\n\nimport \"testing\"\nimport \"testing/synctest\"\n\nfunc TestA(t *testing.T) {\n\tt.Parallel()\n\tsynctest.Test(t, func(t *testing.T) {\n\t\ta := 1\n\t\twork(a)\n\t})\n}\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := convertSource(t, tt.src, true); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			trial := convertSource(t, tt.src, false)
			if got, want := strings.Count(trial, "\n"), strings.Count(tt.src, "\n"); got != want {
				t.Errorf("trial version has %d lines, want %d, or reported positions will be wrong:\n%s", got, want, trial)
			}
		})
	}
}

func TestParseTestSource(t *testing.T) {
	f, err := parseTestSource("x_test.go", []byte(`package x

import "testing"

type suite struct{}

func (suite) TestMethod(t *testing.T) {}
func TestMain(m *testing.M)          {}
func Testlower(t *testing.T)         {}
func TestGeneric[P any](t *testing.T) {}
func TestTwo(t *testing.T, n int)    {}
func BenchmarkB(b *testing.B)        {}
func Test(t *testing.T)              { work() }
func Test_x(t *testing.T)            { other.Run("a", func(t *testing.T) { work() }) }
func TestMixed(t *testing.T) {
	t.Run("named", named)
	t.Run("literal", func(t *testing.T) { work() })
}
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, fn := range f.tests {
		got = append(got, fn.name)
		if fn.reason != "" || len(fn.bodies) != 1 {
			t.Errorf("%s: %d bodies, reason %q", fn.name, len(fn.bodies), fn.reason)
		}
	}
	if s := strings.Join(got, " "); s != "Test Test_x TestMixed" {
		t.Errorf("found %q", s)
	}
}

func TestAtLeast125(t *testing.T) {
	for version, want := range map[string]bool{
		"1.24": false, "1.24.9": false, "1.25": true, "1.25rc1": true, "1.25.0": true, "1.30.1": true, "2.0": true, "1.9": false, "": false,
	} {
		if got := atLeast125(version); got != want {
			t.Errorf("atLeast125(%q) = %v", version, got)
		}
	}
}

func TestBlockPosition(t *testing.T) {
	if got := blockPosition("example.com/p.v2/a.go:12.3,14.5"); got != "a.go:12" {
		t.Errorf("got %q", got)
	}
}

func TestLostCoverage(t *testing.T) {
	set := func(blocks ...string) map[string]bool {
		m := map[string]bool{}
		for _, b := range blocks {
			m[b] = true
		}
		return m
	}
	for _, tt := range []struct {
		name                     string
		converted, first, second map[string]bool
		want                     string
	}{
		{"same", set("a", "b"), set("a", "b"), set("a", "b"), ""},
		{"covers more", set("a", "b", "c"), set("a"), set("b"), ""},
		{"always lost", set("a"), set("a", "b"), set("a", "b"), "b"},
		{"only the first original run got there", set("a"), set("a", "b"), set("a"), "b"},
		{"only the second original run got there", set("a"), set("a"), set("a", "b"), "b"},
	} {
		if got := lostCoverage(tt.converted, tt.first, tt.second); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}
