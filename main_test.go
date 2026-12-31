package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/works.golden")

// sample copies testdata/sample so tests can change it.
func sample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/sample")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func synctestify(t *testing.T, wantCode int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), args, &stdout, &stderr); code != wantCode {
		t.Fatalf("synctestify %s: exit code %d, want %d\n%s%s", args, code, wantCode, &stdout, &stderr)
	}
	return stdout.String() + stderr.String()
}

func jsonReports(t *testing.T, args ...string) []*report {
	t.Helper()
	var reports []*report
	if err := json.Unmarshal([]byte(synctestify(t, 0, append([]string{"-json"}, args...)...)), &reports); err != nil {
		t.Fatal(err)
	}
	return reports
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReport(t *testing.T) {
	t.Parallel()
	dir := sample(t)
	path := filepath.Join(dir, "works", "works_test.go")
	before := read(t, path)

	out := synctestify(t, 0, "-C", dir, "-diff", "./works")
	if !strings.Contains(out, "5 of 5 slow tests can move to the fake clock") || !strings.Contains(out, "+\tsynctest.Test(t, func(t *testing.T) {") {
		t.Errorf("unexpected report:\n%s", out)
	}
	if read(t, path) != before {
		t.Error("changed a file without -w")
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	dir := sample(t)
	path := filepath.Join(dir, "works", "works_test.go")

	out := synctestify(t, 0, "-C", dir, "-w", "./works")
	if !strings.Contains(out, "5 of 5 slow tests moved to the fake clock") {
		t.Errorf("unexpected report:\n%s", out)
	}
	const golden = "testdata/works.golden"
	after := read(t, path)
	if *update {
		if err := os.WriteFile(golden, []byte(after), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if after != read(t, golden) {
		t.Errorf("result differs from %s:\n%s", golden, after)
	}

	cmd := exec.Command("go", "test", "-count=1", "./works")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("converted tests fail: %v\n%s", err, out)
	}
	if out := synctestify(t, 0, "-C", dir, "./works"); !strings.Contains(out, "No slow tests found.") {
		t.Errorf("second run found something to do:\n%s", out)
	}
}

func TestRefuses(t *testing.T) {
	t.Parallel()
	want := map[string][2]string{ // test: reason, detail
		"TestNetwork":        {"waits on real network or pipe I/O", "refuses_test.go:33"},
		"TestMutex":          {"waits on a mutex, which stops the fake clock", "refuses_test.go:45"},
		"TestProcess":        {"isn't faster on the fake clock", ""},
		"TestSharedChannel":  {"isn't faster on the fake clock", ""},
		"TestLeak":           {"leaves goroutines running when it ends", "refuses_test.go:70"},
		"TestPolls":          {"keeps polling without sleeping", "refuses_test.go:7"},
		"TestCPU":            {"isn't faster on the fake clock", ""},
		"TestSkipsItself":    {"skips itself on the fake clock", ""},
		"TestLosesCoverage":  {"no longer runs some of the code it tests", "refuses.go:"}, // the exact line depends on the Go version
		"TestWallClock":      {"fails on the fake clock", "year is 2000"},
		"TestNamedSubtest":   {"its subtests are separate functions", ""},
		"TestHelperSubtest":  {"starts subtests from a helper", ""},
		"TestHelperParallel": {"calls t.Parallel from a helper", ""},
		"TestDeadline":       {"calls t.Deadline", ""},
		"TestUnnamedParam":   {"its *testing.T parameter has no name", ""},
		"TestNeedsNeighbor2": {"fails when run by itself, even unconverted", "TestNeedsNeighbor1 didn't run"},
	}
	// Stuck tests take a while to give up on, so split the work.
	const groups = 5
	names := slices.Sorted(maps.Keys(want))
	for i := range groups {
		var group []string
		for j := i; j < len(names); j += groups {
			group = append(group, names[j])
		}
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			filter := "^(TestNeedsNeighbor1|" + strings.Join(group, "|") + ")$"
			reports := jsonReports(t, "-C", "testdata/sample", "-stuck=2s", "-run="+filter, "./refuses")
			if len(reports) != 1 || reports[0].Error != "" || len(reports[0].Results) != len(group) {
				t.Fatalf("got %+v, want results for %s", reports[0], group)
			}
			for _, r := range reports[0].Results {
				if w := want[r.Test]; !strings.HasPrefix(r.Reason, w[0]) || !strings.Contains(r.Detail, w[1]) {
					t.Errorf("%s: reason %q, detail %q; want %q", r.Test, r.Reason, r.Detail, w)
				}
			}
		})
	}
}

// Setup that runs once per process mustn't be averaged away over the repeats.
func TestTimesIncludeSetup(t *testing.T) {
	t.Parallel()
	r := jsonReports(t, "-C", "testdata/sample", "./setup")[0].Results[0]
	if r.Reason != "" || r.Before < 0.5 || r.After < 0.1 {
		t.Errorf("%.2fs -> %.2fs, reason %q; want at least 0.50s -> 0.10s", r.Before, r.After, r.Reason)
	}
}

// A timer that outlives the test mustn't count as code that the test runs, even
// if it fires while the test is being repeated.
func TestIgnoresLeftoverTimers(t *testing.T) {
	t.Parallel()
	r := jsonReports(t, "-C", "testdata/sample", "./leftover")[0].Results[0]
	if r.Reason != "" {
		t.Errorf("reason %q, detail %q; want it converted", r.Reason, r.Detail)
	}
}

func TestNameConflict(t *testing.T) {
	t.Parallel()
	r := jsonReports(t, "-C", "testdata/sample", "./conflict")[0].Results[0]
	if r.Reason != "doesn't compile when converted" || !strings.HasPrefix(r.Detail, "conflict_test.go:8:6: synctest already declared") {
		t.Errorf("reason %q, detail %q", r.Reason, r.Detail)
	}
}

func TestOldGoVersion(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(sample(t), "oldgo")
	path := filepath.Join(dir, "old_test.go")
	before := read(t, path)
	out := synctestify(t, 0, "-C", dir, "-w")
	if !strings.Contains(out, "go.mod says go 1.23") || !strings.Contains(out, "ok  TestOld") {
		t.Errorf("unexpected report:\n%s", out)
	}
	if read(t, path) != before {
		t.Error("saved a file that its module's Go version can't build")
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":        "module example.com/broken\n\ngo 1.25\n",
		"x/x_test.go":   "package x\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { undefined() }\n",
		"none/none.go":  "package none\n",
		"die/a_test.go": "package die\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(*testing.M) { println(\"no database\"); os.Exit(3) }\n\nfunc TestX(t *testing.T) {}\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		code int
		args []string
		want string
	}{
		{1, []string{"./x"}, "undefined: undefined"},
		{1, []string{"./die"}, "tests don't run: no database"},
		{0, []string{"./none"}, "No slow tests found."},
		{2, []string{"./missing"}, "go list: "},
		{2, []string{"-n=0"}, "must be at least 1"},
		{2, []string{"-json", "-diff"}, "can't be used together"},
		{2, []string{"-nope"}, "flag provided but not defined"},
	} {
		if out := synctestify(t, tt.code, append([]string{"-C", dir}, tt.args...)...); !strings.Contains(out, tt.want) {
			t.Errorf("%s: got %q, want it to contain %q", tt.args, out, tt.want)
		}
	}
}

func TestSaveKeepsConcurrentEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a_test.go")
	if err := os.WriteFile(path, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := save([]*fileChange{{path, []byte("original"), []byte("converted")}}); err == nil {
		t.Error("overwrote a file that had changed")
	}
	if got := read(t, path); got != "edited" {
		t.Errorf("file is now %q", got)
	}
}
