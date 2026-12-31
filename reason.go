package main

import (
	"path/filepath"
	"regexp"
	"strings"
)

// explain says why a converted test didn't pass, from what its binary printed.
// detail points at the most useful line of output or source.
func explain(r *testRun, dir string) (reason, detail string) {
	out := r.output
	for _, known := range []struct{ text, reason string }{
		{"t.Parallel called inside synctest bubble", "calls t.Parallel from a helper or condition"},
		{"t.Run called inside synctest bubble", "starts subtests from a helper"},
		{"t.Deadline called inside synctest bubble", "calls t.Deadline, which synctest doesn't allow"},
		{"synctest.Run called from within a synctest bubble", "already starts a synctest bubble in a helper"},
		{"main bubble goroutine has exited but blocked goroutines remain", "leaves goroutines running when it ends"},
		{"deadlock: all goroutines in bubble are blocked", "waits for something that only happens outside the test"},
		{"from outside bubble", "shares a channel or timer with code outside the test"},
		{"called from inside and outside synctest bubble", "shares a WaitGroup with code outside the test"},
		{"called from multiple synctest bubbles", "shares a WaitGroup with other tests"},
	} {
		if strings.Contains(out, known.text) {
			return known.reason, stackLocation(out, dir)
		}
	}
	if r.timedOut {
		return explainHang(out, dir)
	}
	if m := panicLine.FindStringSubmatch(out); m != nil {
		return "panics on the fake clock", m[1]
	}
	return "fails on the fake clock", failureLine(out)
}

// frameMarkers removes the control characters that testing adds for test2json.
var frameMarkers = strings.NewReplacer("\x16", "", "\x0e", "", "\x0f", "")

var (
	panicLine       = regexp.MustCompile(`(?m)^\s*((?:panic|fatal error): .*)$`)
	goroutineHeader = regexp.MustCompile(`^goroutine \d+ .*?\[([^\]]*)\]`)
	sourceLine      = regexp.MustCompile(`^\t(.+\.go):(\d+)`)
	testLogLine     = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)
)

// explainHang finds the goroutine that kept the fake clock from advancing. It
// only moves once every goroutine in the bubble is durably blocked, so the
// culprit is one that is waiting in some other way.
func explainHang(out, dir string) (reason, detail string) {
	reason = "never finishes on the fake clock"
	for _, block := range strings.Split(out, "\n\n") {
		header, _, _ := strings.Cut(strings.TrimLeft(block, "\n"), "\n")
		m := goroutineHeader.FindStringSubmatch(header)
		if m == nil || !strings.Contains(m[1], "synctest bubble") || strings.Contains(m[1], "(durable)") {
			continue
		}
		state, _, _ := strings.Cut(m[1], ",")
		switch {
		case state == "IO wait":
			reason = "waits on real network or pipe I/O"
		case strings.HasPrefix(state, "sync.Mutex") || strings.HasPrefix(state, "sync.RWMutex"):
			reason = "waits on a mutex, which stops the fake clock"
		case state == "syscall":
			reason = "waits on a system call or another process"
		case strings.HasPrefix(state, "chan ") || strings.HasPrefix(state, "select"):
			reason = "waits on a channel created outside the test"
		case state == "running" || state == "runnable":
			reason = "keeps polling without sleeping, so the fake clock never moves"
		default:
			reason = "waits in a way that stops the fake clock (" + state + ")"
		}
		return reason, stackLocation(block, dir)
	}
	return reason, ""
}

// stackLocation returns the first line of a stack trace that is in dir.
func stackLocation(stack, dir string) string {
	for line := range strings.Lines(stack) {
		if m := sourceLine.FindStringSubmatch(line); m != nil && filepath.Dir(m[1]) == dir {
			return filepath.Base(m[1]) + ":" + m[2]
		}
	}
	return ""
}

func failureLine(out string) string {
	for line := range strings.Lines(out) {
		line = frameMarkers.Replace(line)
		if testLogLine.MatchString(line) && !strings.Contains(line, skipMarker) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}
