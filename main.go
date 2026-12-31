// Synctestify moves slow, timing-dependent Go tests onto the fake clock in
// testing/synctest, and checks that they still work there.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const usage = `Usage: synctestify [flags] [packages]

Synctestify finds slow Go tests, tries each one on the fake clock in
testing/synctest, and reports which ones still pass there. It changes nothing
unless you pass -w.

It runs the tests in the packages you name many times, so don't point it at
tests that are unsafe to repeat.

Flags:
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var c config
	flags := flag.NewFlagSet("synctestify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(stderr, usage)
		flags.PrintDefaults()
	}
	write := flags.Bool("w", false, "save the converted tests")
	diff := flags.Bool("diff", false, "print the changes as a diff")
	asJSON := flags.Bool("json", false, "print the report as JSON")
	jobs := flags.Int("p", max(1, runtime.NumCPU()/4), "`packages` to work on at the same time")
	flags.StringVar(&c.dir, "C", "", "change to `dir` first")
	flags.DurationVar(&c.min, "min", 50*time.Millisecond, "ignore tests faster than this")
	flags.IntVar(&c.runs, "n", 20, "`times` a converted test must pass on one CPU, and again on all CPUs")
	flags.StringVar(&c.filter, "run", "", "only look at tests matching this `regexp`")
	flags.StringVar(&c.tags, "tags", "", "comma-separated build `tags`")
	flags.BoolVar(&c.race, "race", true, "use the race detector")
	flags.DurationVar(&c.grace, "stuck", 5*time.Second, "give up on a converted test once it takes this much longer than the original")
	flags.DurationVar(&c.timeout, "timeout", 10*time.Minute, "time limit for running a package's tests")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "synctestify:", err)
		return 2
	}
	if c.runs < 1 || *jobs < 1 {
		return fail(errors.New("-n and -p must be at least 1"))
	}
	if *asJSON && *diff {
		return fail(errors.New("-json and -diff can't be used together"))
	}
	if err := c.checkToolchain(ctx); err != nil {
		return fail(err)
	}
	patterns := flags.Args()
	if len(patterns) == 0 {
		patterns = []string{"."}
	}
	pkgs, err := c.listPackages(ctx, patterns)
	if err != nil {
		return fail(err)
	}

	// Convert packages concurrently, but report them in order.
	reports := make([]chan *report, len(pkgs))
	for i := range reports {
		reports[i] = make(chan *report, 1)
	}
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(*jobs, len(pkgs)) {
		wg.Go(func() {
			for i := range next {
				reports[i] <- c.convert(ctx, pkgs[i])
			}
		})
	}
	go func() {
		for i := range pkgs {
			next <- i
		}
		close(next)
	}()

	var s summary
	all := []*report{}
	for _, ch := range reports {
		rep := <-ch
		if ctx.Err() != nil {
			continue
		}
		if *write && rep.Error == "" && rep.OldGo == "" {
			if err := save(rep.files); err != nil {
				rep.Error = err.Error()
			}
		}
		s.add(rep)
		all = append(all, rep)
		if !*asJSON {
			printReport(stdout, rep)
			if *diff && rep.Error == "" {
				if err := printDiff(ctx, stdout, rep.files); err != nil {
					return fail(err)
				}
			}
		}
	}
	wg.Wait()
	if ctx.Err() != nil {
		return fail(errors.New("interrupted"))
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(all); err != nil {
			return fail(err)
		}
	} else {
		s.print(stdout, *write)
	}
	if s.errors > 0 {
		return 1
	}
	return 0
}

type summary struct {
	slow, converted, blocked, errors int
	before, after                    float64
}

func (s *summary) add(rep *report) {
	if rep.Error != "" {
		s.errors++
		return
	}
	for _, r := range rep.Results {
		s.slow++
		if r.converted() {
			s.converted++
			s.before += r.Before
			s.after += r.After
			if rep.OldGo != "" {
				s.blocked++
			}
		}
	}
}

func (s *summary) print(w io.Writer, wrote bool) {
	if s.slow == 0 {
		if s.errors == 0 {
			fmt.Fprintln(w, "No slow tests found.")
		}
		return
	}
	verb := "can move"
	if wrote && s.blocked == 0 {
		verb = "moved"
	}
	fmt.Fprintf(w, "%d of %d slow tests %s to the fake clock", s.converted, s.slow, verb)
	if s.converted == 0 {
		fmt.Fprintln(w, ".")
		return
	}
	fmt.Fprintf(w, ": %.2fs -> %.2fs.\n", s.before, s.after)
	if s.blocked > 0 {
		fmt.Fprintf(w, "%d of them need a newer Go version in go.mod before they can be saved.\n", s.blocked)
	}
	if !wrote && s.converted > s.blocked {
		fmt.Fprintln(w, "Run again with -w to save the changes, or -diff to see them.")
	}
}

func printReport(w io.Writer, rep *report) {
	if rep.Error == "" && len(rep.Results) == 0 {
		return
	}
	fmt.Fprintln(w, rep.Package)
	if rep.Error != "" {
		fmt.Fprintf(w, "  error: %s\n\n", rep.Error)
		return
	}
	width := 0
	for _, r := range rep.Results {
		width = max(width, len(r.Test))
	}
	for _, r := range rep.Results {
		if r.converted() {
			fmt.Fprintf(w, "  ok  %-*s  %6.2fs -> %.2fs\n", width, r.Test, r.Before, r.After)
			continue
		}
		fmt.Fprintf(w, "  no  %-*s  %6.2fs  %s\n", width, r.Test, r.Before, r.Reason)
		if r.Detail != "" {
			fmt.Fprintf(w, "      %-*s           %s\n", width, "", r.Detail)
		}
	}
	if rep.OldGo != "" {
		fmt.Fprintf(w, "  note: go.mod says go %s; testing/synctest needs 1.25 or newer\n", rep.OldGo)
	}
	fmt.Fprintln(w)
}

// save writes the changed files, unless one was edited in the meantime.
func save(files []*fileChange) error {
	for _, f := range files {
		now, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		if !bytes.Equal(now, f.old) {
			return fmt.Errorf("%s changed while its tests were running, so nothing was saved", f.path)
		}
	}
	for _, f := range files {
		// The file exists, so this keeps its permissions.
		if err := os.WriteFile(f.path, f.new, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func printDiff(ctx context.Context, w io.Writer, files []*fileChange) error {
	tmp, err := os.MkdirTemp("", "synctestify-diff-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, f := range files {
		name := f.path
		if wd, err := os.Getwd(); err == nil {
			if rel, err := filepath.Rel(wd, f.path); err == nil && filepath.IsLocal(rel) {
				name = rel
			}
		}
		oldPath, newPath := filepath.Join(tmp, "old"), filepath.Join(tmp, "new")
		if err := errors.Join(os.WriteFile(oldPath, f.old, 0o600), os.WriteFile(newPath, f.new, 0o600)); err != nil {
			return err
		}
		out, err := exec.CommandContext(ctx, "diff", "-u", "-L", "a/"+name, "-L", "b/"+name, oldPath, newPath).Output()
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) { // 1 means the files differ
			return fmt.Errorf("diff: %w", err)
		}
		fmt.Fprintf(w, "%s\n", out)
	}
	return nil
}
