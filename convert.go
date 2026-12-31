package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

type config struct {
	dir     string        // where to run the go command
	min     time.Duration // ignore tests faster than this
	runs    int           // times a converted test must pass, per CPU setting
	timeout time.Duration // for running a package's tests unconverted
	grace   time.Duration // extra time a converted test gets before it counts as stuck
	filter  string        // -test.run pattern
	tags    string
	race    bool
}

// result is the verdict on one slow test. Reason is empty if it was converted.
type result struct {
	Test   string  `json:"test"`
	File   string  `json:"file"`
	Line   int     `json:"line"`
	Before float64 `json:"before_seconds"`
	After  float64 `json:"after_seconds,omitempty"`
	Reason string  `json:"reason,omitempty"`
	Detail string  `json:"detail,omitempty"`

	test *testFunc
}

func (r *result) converted() bool { return r.Reason == "" }

type report struct {
	Package string    `json:"package"`
	Results []*result `json:"results,omitempty"`
	Error   string    `json:"error,omitempty"`
	OldGo   string    `json:"go_version_too_old,omitempty"` // set if go.mod's version predates synctest

	files []*fileChange
}

type fileChange struct {
	path     string
	old, new []byte
}

// convert finds pkg's slow tests, tries each one on synctest's fake clock and
// reports which ones work there. It doesn't change pkg's files.
func (c *config) convert(ctx context.Context, pkg *goPackage) *report {
	rep := &report{Package: pkg.ImportPath}
	if !pkg.goVersionOK() {
		rep.OldGo = pkg.Module.GoVersion
	}
	if err := c.convertPackage(ctx, pkg, rep); err != nil {
		rep.Error = err.Error()
		rep.files = nil
	}
	return rep
}

func (c *config) convertPackage(ctx context.Context, pkg *goPackage, rep *report) error {
	tests := map[string]*testFunc{}
	for _, path := range pkg.testFiles() {
		f, err := parseTestFile(path)
		if err != nil {
			return err
		}
		for _, t := range f.tests {
			tests[t.name] = t
		}
	}
	if len(tests) == 0 {
		return nil
	}
	tmp, err := os.MkdirTemp("", "synctestify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	original, err := c.compile(ctx, pkg, tmp, "original", true, nil)
	if err != nil {
		return fmt.Errorf("tests don't build: %w", err)
	}
	baseline, err := c.run(ctx, pkg, original, c.timeout)
	if err != nil {
		return err
	}
	if len(baseline.tests) == 0 && !baseline.ok {
		return errors.New("tests don't run: " + firstNonEmpty(lastLine(baseline.output), "no output"))
	}

	var candidates []*result
	for _, name := range slices.Sorted(maps.Keys(tests)) {
		t, o := tests[name], baseline.tests[name]
		if t.bubble || o.passed == 0 || o.mean() < c.min.Seconds() {
			continue
		}
		r := &result{Test: name, File: t.file.path, Line: t.line, Before: o.mean(), Reason: t.reason, test: t}
		rep.Results = append(rep.Results, r)
		if r.Reason == "" {
			candidates = append(candidates, r)
		}
	}
	trial, candidates, err := c.compileTrial(ctx, pkg, tmp, candidates)
	if err != nil {
		return err
	}
	var accepted []*result
	for _, r := range candidates {
		if err := c.try(ctx, pkg, original, trial, r); err != nil {
			return err
		}
		if r.converted() {
			accepted = append(accepted, r)
		}
	}
	if len(accepted) == 0 {
		return nil
	}
	rep.files, err = c.finish(ctx, pkg, tmp, baseline, accepted)
	return err
}

// compileTrial builds one binary with every candidate converted. If that
// doesn't compile, it finds out which candidates are to blame and leaves them out.
func (c *config) compileTrial(ctx context.Context, pkg *goPackage, tmp string, candidates []*result) (string, []*result, error) {
	if len(candidates) == 0 {
		return "", nil, nil
	}
	build := func(name string, results []*result) (string, error) {
		changes, err := render(results, false)
		if err != nil {
			return "", err
		}
		return c.compile(ctx, pkg, tmp, name, false, contents(changes))
	}
	bin, err := build("trial", candidates)
	var failed *compileError
	if err == nil || !errors.As(err, &failed) {
		return bin, candidates, err
	}
	var good []*result
	for i, r := range candidates {
		if _, err := build(fmt.Sprintf("single%d", i), []*result{r}); errors.As(err, &failed) {
			r.Reason, r.Detail = "doesn't compile when converted", failed.Error()
		} else if err != nil {
			return "", nil, err
		} else {
			good = append(good, r)
		}
	}
	if len(good) == 0 {
		return "", nil, nil
	}
	bin, err = build("trial2", good)
	return bin, good, err
}

// try decides whether one converted test is a faithful, faster replacement.
func (c *config) try(ctx context.Context, pkg *goPackage, original, trial string, r *result) error {
	limit := time.Duration(r.Before*float64(time.Second)) + c.grace

	first, err := c.runOne(ctx, pkg, trial, limit, r.Test)
	if err != nil {
		return err
	}
	if !first.passed(r.Test) {
		r.Reason, r.Detail = explain(first, pkg.Dir)
	}

	alone, err := c.runOne(ctx, pkg, original, 2*limit, r.Test)
	if err != nil {
		return err
	}
	if !alone.passed(r.Test) {
		r.Reason, r.Detail = "fails when run by itself, even unconverted", failureLine(alone.output)
	}
	if !r.converted() {
		return nil
	}
	// Both are from the first run in a new process. Later runs in the same one
	// can be faster, because setup that's done once is already out of the way.
	r.Before = alone.tests[r.Test].mean()
	r.After = first.tests[r.Test].mean()
	if r.After > r.Before/2 {
		r.Reason = fmt.Sprintf("isn't faster on the fake clock (%.2fs), so it waits on something real or uses the CPU", r.After)
		return nil
	}

	// Timing bugs show up under different schedules, so use one CPU and all of them.
	cpus := []string{"1"}
	if n := runtime.NumCPU(); n > 1 {
		cpus = append(cpus, fmt.Sprint(n))
	}
	repeats := c.runs * len(cpus)
	limit = time.Duration(3*r.After*float64(repeats)*float64(time.Second)) + 15*time.Second
	many, err := c.runOne(ctx, pkg, trial, limit, r.Test, fmt.Sprintf("-test.count=%d", c.runs), "-test.cpu="+strings.Join(cpus, ","))
	if err != nil {
		return err
	}
	if !many.passed(r.Test) {
		o := many.tests[r.Test]
		reason, detail := explain(many, pkg.Dir)
		r.Reason, r.Detail = fmt.Sprintf("passed only %d of %d runs: %s", o.passed, repeats, reason), detail
		return nil
	}
	if name := newlySkipped(alone, many); name != "" {
		r.Reason = "skips itself on the fake clock"
		return nil
	}

	// A test can also pass by no longer reaching the code it's meant to check.
	// Timing decides which branches the original takes, so run it more often to
	// see more of them. One that it only takes sometimes counts too: a race that
	// the fake clock always settles the same way is a race that's no longer tested.
	//
	// Each run gets its own process. Otherwise a timer that one run leaves behind
	// can fire during the next, and count as code that the test runs.
	originals := []map[string]bool{alone.covered}
	limit = time.Duration(3*r.Before*float64(time.Second)) + 15*time.Second
	for _, cpu := range cpus {
		for range originalRuns(r.Before) {
			again, err := c.runOne(ctx, pkg, original, limit, r.Test, "-test.cpu="+cpu)
			if err != nil {
				return err
			}
			originals = append(originals, again.covered)
		}
	}
	if block := lostCoverage(many.covered, originals...); block != "" {
		r.Reason, r.Detail = "no longer runs some of the code it tests", blockPosition(block)
		return nil
	}
	return nil
}

// finish renders the files to save and checks them as a whole: exactly this
// code must build, and no test in the package may start failing.
func (c *config) finish(ctx context.Context, pkg *goPackage, tmp string, baseline *testRun, accepted []*result) ([]*fileChange, error) {
	changes, err := render(accepted, true)
	if err != nil {
		return nil, err
	}
	// Vet rejects synctest in modules with an older Go version. Those files
	// aren't saved, so it doesn't matter there.
	bin, err := c.compile(ctx, pkg, tmp, "final", pkg.goVersionOK(), contents(changes))
	if err != nil {
		return nil, fmt.Errorf("converted package doesn't build: %w", err)
	}
	final, err := c.run(ctx, pkg, bin, c.timeout)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(baseline.tests)) {
		if before, after := baseline.tests[name], final.tests[name]; before.failed == 0 && (after.failed > 0 || after == outcome{}) {
			return nil, fmt.Errorf("%s fails once the package is converted, so nothing was changed", name)
		}
	}
	return changes, nil
}

// render produces the new contents of every file that has a test in results.
func render(results []*result, pretty bool) ([]*fileChange, error) {
	byFile := map[*testFile][]*testFunc{}
	for _, r := range results {
		byFile[r.test.file] = append(byFile[r.test.file], r.test)
	}
	var changes []*fileChange
	for f, tests := range byFile {
		text, err := f.render(tests, pretty)
		if err != nil {
			return nil, err
		}
		changes = append(changes, &fileChange{f.path, f.src, text})
	}
	slices.SortFunc(changes, func(a, b *fileChange) int { return strings.Compare(a.path, b.path) })
	return changes, nil
}

func contents(changes []*fileChange) map[string][]byte {
	files := map[string][]byte{}
	for _, ch := range changes {
		files[ch.path] = ch.new
	}
	return files
}

func (r *testRun) passed(test string) bool {
	o := r.tests[test]
	return r.ok && o.passed > 0 && o.failed == 0
}

var skippedInBubble = regexp.MustCompile(skipMarker + ` (\S+)`)

// newlySkipped returns a test that skipped itself in a bubble but not before.
func newlySkipped(original, converted *testRun) string {
	for _, m := range skippedInBubble.FindAllStringSubmatch(converted.output, -1) {
		if original.tests[m[1]].skipped == 0 {
			return m[1]
		}
	}
	return ""
}

// originalRuns returns how often to repeat an unconverted test on each CPU
// setting: for about 15 seconds in total, within reason.
func originalRuns(seconds float64) int {
	return min(max(2, int(15/2/max(seconds, 0.01))), 20)
}

// lostCoverage returns the first block that any original run covered and the
// converted runs didn't.
func lostCoverage(converted map[string]bool, originals ...map[string]bool) string {
	var lost []string
	for _, covered := range originals {
		for block := range covered {
			if !converted[block] {
				lost = append(lost, block)
			}
		}
	}
	if len(lost) == 0 {
		return ""
	}
	return slices.Min(lost)
}

// blockPosition turns a coverage block like "example.com/p/a.go:12.3,14.5" into "a.go:12".
func blockPosition(block string) string {
	pos, _, _ := strings.Cut(filepath.Base(block), ",")
	if i := strings.LastIndex(pos, "."); i > strings.LastIndex(pos, ":") {
		pos = pos[:i]
	}
	return pos
}

func lastLine(s string) string {
	last := ""
	for line := range strings.Lines(s) {
		// The coverage runtime prints this if a package has no code besides tests.
		if line = strings.TrimSpace(line); line != "" && line != "program not built with -cover" {
			last = line
		}
	}
	return last
}
