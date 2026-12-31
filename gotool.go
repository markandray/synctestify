package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// goPackage is the part of `go list -json` output that synctestify uses.
type goPackage struct {
	Dir          string
	ImportPath   string
	TestGoFiles  []string
	XTestGoFiles []string
	Module       *struct{ GoVersion string }
}

func (p *goPackage) testFiles() []string {
	var files []string
	for _, name := range append(append([]string{}, p.TestGoFiles...), p.XTestGoFiles...) {
		files = append(files, filepath.Join(p.Dir, name))
	}
	return files
}

// goVersionOK reports whether code in p's module may import testing/synctest.
func (p *goPackage) goVersionOK() bool {
	return p.Module == nil || p.Module.GoVersion == "" || atLeast125(p.Module.GoVersion)
}

func atLeast125(version string) bool {
	m := goVersion.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 1 || major == 1 && minor >= 25
}

var goVersion = regexp.MustCompile(`^(\d+)\.(\d+)`)

func (c *config) checkToolchain(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "go", "env", "GOVERSION")
	cmd.Dir = c.dir
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("can't run the go command: %w", err)
	}
	version := strings.TrimSpace(string(out))
	if v, ok := strings.CutPrefix(version, "go"); ok && !atLeast125(v) {
		return fmt.Errorf("testing/synctest needs Go 1.25 or newer, but this is %s", version)
	}
	return nil
}

func (c *config) listPackages(ctx context.Context, patterns []string) ([]*goPackage, error) {
	args := []string{"list", "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,Module"}
	if c.tags != "" {
		args = append(args, "-tags="+c.tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(append(args, "--"), patterns...)...)
	cmd.Dir = c.dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %s", firstNonEmpty(strings.TrimSpace(stderr.String()), err.Error()))
	}
	var pkgs []*goPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		p := new(goPackage)
		if err := dec.Decode(p); err == io.EOF {
			return pkgs, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// compile builds pkg's test binary, replacing files by the given contents
// through an overlay so the package's own files are never touched. With vet
// set, it also has to pass the checks that `go test` does.
func (c *config) compile(ctx context.Context, pkg *goPackage, tmp, name string, vet bool, files map[string][]byte) (string, error) {
	bin := filepath.Join(tmp, name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	args := []string{"test", "-c", "-o", bin, "-covermode=atomic"}
	if !vet {
		args = append(args, "-vet=off")
	}
	if c.race {
		args = append(args, "-race")
	}
	if c.tags != "" {
		args = append(args, "-tags="+c.tags)
	}
	var replaced map[string]string
	if len(files) > 0 {
		overlay, replace, err := writeOverlay(tmp, name, files)
		if err != nil {
			return "", err
		}
		args = append(args, "-overlay="+overlay)
		replaced = replace
	}
	cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
	cmd.Dir = pkg.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		text := string(out)
		for path, copied := range replaced {
			text = strings.ReplaceAll(text, copied, filepath.Base(path))
		}
		return "", &compileError{text}
	}
	return bin, nil
}

type compileError struct{ output string }

func (e *compileError) Error() string {
	for line := range strings.Lines(e.output) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return "go test -c failed"
}

func writeOverlay(tmp, name string, files map[string][]byte) (overlay string, replace map[string]string, err error) {
	replace = map[string]string{}
	for path, content := range files {
		copied := filepath.Join(tmp, fmt.Sprintf("%s-%d-%s", name, len(replace), filepath.Base(path)))
		if err := os.WriteFile(copied, content, 0o600); err != nil {
			return "", nil, err
		}
		replace[path] = copied
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", nil, err
	}
	overlay = filepath.Join(tmp, name+"-overlay.json")
	return overlay, replace, os.WriteFile(overlay, data, 0o600)
}

// outcome is what one test did over all its runs in a test binary.
type outcome struct {
	passed, failed, skipped int
	seconds                 float64
}

func (o outcome) mean() float64 {
	return o.seconds / float64(max(1, o.passed+o.failed+o.skipped))
}

type testRun struct {
	output   string
	tests    map[string]outcome
	timedOut bool
	ok       bool // the binary exited successfully
	covered  map[string]bool
}

// In test2json mode, testing marks its own lines with a ^V, so they can't be
// confused with a test's output.
var resultLine = regexp.MustCompile(`\x16--- (PASS|FAIL|SKIP): (\S+) \((\d+\.\d+)s\)`)

// run executes a package's test binary the way `go test` would.
func (c *config) run(ctx context.Context, pkg *goPackage, bin string, timeout time.Duration) (*testRun, error) {
	return c.exec(ctx, pkg, bin, timeout, false, "-test.run="+c.filter)
}

// runOne runs a single test. Flags can repeat it or change its settings.
func (c *config) runOne(ctx context.Context, pkg *goPackage, bin string, timeout time.Duration, test string, flags ...string) (*testRun, error) {
	return c.exec(ctx, pkg, bin, timeout, true, append(flags, "-test.run=^"+regexp.QuoteMeta(test)+"$")...)
}

func (c *config) exec(ctx context.Context, pkg *goPackage, bin string, timeout time.Duration, single bool, args ...string) (*testRun, error) {
	profile := bin + ".cover"
	os.Remove(profile)
	args = append([]string{
		"-test.v=test2json", "-test.paniconexit0", "-test.coverprofile=" + profile,
		"-test.timeout=" + timeout.String(),
	}, args...)

	// The binary stops itself at -test.timeout and prints its goroutines, which
	// explain what it was waiting for. The context is only a backstop.
	runCtx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = pkg.Dir
	cmd.WaitDelay = 2 * time.Second
	if single {
		// The race detector waits a second before exiting, to catch races in
		// goroutines that are still running. A bubble doesn't allow those, so
		// skip the wait when running a single test. Whole packages keep it.
		cmd.Env = append(cmd.Environ(), strings.TrimSpace("GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) && runCtx.Err() == nil {
		return nil, err
	}

	r := &testRun{output: out.String(), ok: err == nil, tests: map[string]outcome{}, covered: readProfile(profile)}
	r.timedOut = runCtx.Err() != nil || strings.Contains(r.output, "panic: test timed out after")
	for _, m := range resultLine.FindAllStringSubmatch(r.output, -1) {
		o := r.tests[m[2]]
		switch m[1] {
		case "PASS":
			o.passed++
		case "FAIL":
			o.failed++
		case "SKIP":
			o.skipped++
		}
		seconds, _ := strconv.ParseFloat(m[3], 64)
		o.seconds += seconds
		r.tests[m[2]] = o
	}
	return r, nil
}

// readProfile returns the blocks of code that a coverage profile marks as run.
func readProfile(path string) map[string]bool {
	covered := map[string]bool{}
	data, err := os.ReadFile(path)
	if err != nil {
		return covered
	}
	for line := range strings.Lines(string(data)) {
		// file.go:12.3,14.5 2 1
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[2] != "0" {
			covered[fields[0]] = true
		}
	}
	return covered
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
