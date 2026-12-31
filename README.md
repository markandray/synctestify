# synctestify

Synctestify moves slow, timing-dependent Go tests onto the fake clock in
[`testing/synctest`](https://pkg.go.dev/testing/synctest), and checks that they
still work there.

```console
$ synctestify ./util/flowcontrol
k8s.io/client-go/util/flowcontrol
  ok  TestIncrementThrottle          2.00s -> 0.00s
  no  TestMultithreadedThrottling    1.01s  leaves goroutines running when it ends
                                            throttle_test.go:27
  ok  TestNeverFake                  1.00s -> 0.00s
  ok  TestThrottle                   1.10s -> 0.00s

3 of 4 slow tests can move to the fake clock: 4.10s -> 0.00s.
Run again with -w to save the changes, or -diff to see them.
```

Tests that sleep or wait for timeouts are slow, and they fail at random when a
CI machine is busy. On a fake clock, time jumps ahead as soon as every goroutine
in the test is waiting, so the same test finishes at once and doesn't depend on
how fast the machine is. Moving a test there by hand is easy to get wrong.
Synctestify makes the change, runs the result, and tells you why if it can't.

## Install

```sh
go install github.com/markandray/synctestify@latest
```

It needs Go 1.25 or newer and has no dependencies.

## Use

```sh
synctestify ./...         # report which tests can move; changes nothing
synctestify -diff ./...   # show the changes
synctestify -w ./...      # save them
```

Synctestify runs the tests in the packages you name many times. Don't point it
at tests that are unsafe to repeat.

| Flag | Default | Meaning |
|---|---|---|
| `-w` | off | save the converted tests |
| `-diff` | off | print the changes as a diff |
| `-json` | off | print the report as JSON |
| `-run regexp` | all | only look at matching tests |
| `-min duration` | `50ms` | ignore tests faster than this |
| `-n times` | `20` | how often a converted test must pass on one CPU, and again on all CPUs |
| `-race` | on | use the race detector; turn it off with `-race=false` |
| `-tags tags` | none | build tags |
| `-p packages` | CPUs / 4 | packages to work on at the same time |
| `-stuck duration` | `5s` | extra time a converted test gets before it counts as stuck |
| `-timeout duration` | `10m` | time limit for a package's tests |
| `-C dir` | `.` | change to this directory first |

The exit code is 0 if every package could be checked, 1 if one couldn't, and 2
if synctestify itself couldn't run.

## What it changes

```diff
 func TestRetry(t *testing.T) {
 	t.Parallel()
-	err := Retry(t.Context(), time.Minute, failOnce())
-	if err != nil {
-		t.Fatal(err)
-	}
+	synctest.Test(t, func(t *testing.T) {
+		err := Retry(t.Context(), time.Minute, failOnce())
+		if err != nil {
+			t.Fatal(err)
+		}
+	})
 }
```

`t.Parallel` and `t.Run` aren't allowed on the fake clock. Synctestify keeps
`t.Parallel` outside, and gives each subtest a clock of its own.

## What it checks

A test that passes isn't always still testing something, so a converted test
has to:

- pass 40 times with the race detector on, half of them on a single CPU
- take less than half as long as before
- not skip itself, which `testing` reports as a pass on the fake clock
- run every line of the package that the original was seen to run

The last check matters most. For example, `Test_loopConditionUntilContext_semantic`
in Kubernetes passes on the fake clock, but no longer reaches the code that
handles a timer and a cancellation arriving together. Synctestify leaves it alone.

Before it saves anything, it also runs the whole package with all changes in
place. Until then it works on copies, so your files stay as they are.

## When it says no

| Reason | What you can do |
|---|---|
| waits on real network or pipe I/O | use an in-memory connection such as `net.Pipe` |
| waits on a mutex, which stops the fake clock | don't sleep while holding a lock |
| leaves goroutines running when it ends | stop them; this is often a real leak |
| keeps polling without sleeping | wait on a channel, or use `synctest.Wait` |
| shares a channel or timer with code outside the test | create it inside the test |
| starts subtests from a helper, or as separate functions | convert those by hand |
| no longer runs some of the code it tests | keep it on the real clock, or test that code separately |

## Results on real packages

Measured on a Mac with Go 1.27.4 and the race detector on. Each time is from a
test's first run in a new process, so it includes setup that only happens once.
Every saved change also passed `go test -race -count=5`.

| Package | Converted | Time for those tests |
|---|---|---|
| `golang.org/x/sync/semaphore` | 1 of 1 | 3.64s -> 0.11s |
| `golang.org/x/sync/singleflight` | 0 of 2 | |
| `k8s.io/client-go/util/flowcontrol` | 3 of 4 | 4.10s -> 0.00s |
| `k8s.io/client-go/util/workqueue` | 2 of 3 | 0.25s -> 0.05s |
| `k8s.io/apimachinery/pkg/util/wait` | 3 of 4 | 1.10s -> 0.00s |
| `k8s.io/apimachinery/pkg/util/runtime` | 1 of 1 | 1.00s -> 0.00s |

## Limits

- Review the changes. If the original reaches some code only rarely,
  synctestify may never see it do so, and can't tell when it's lost.
- It only looks at tests that pass today. Fix or skip failing ones first.
- It compares the code of the package being tested, not of other packages.
- It converts a whole test or none of it, even if only one subtest is in the way.
- Test suites from other libraries, such as testify's, aren't supported.
- It doesn't save changes in modules whose `go.mod` asks for a Go version
  before 1.25, because `testing/synctest` doesn't exist there.

## Contributing

Bug reports are most useful with a small test that synctestify converts wrongly
or refuses for the wrong reason. `testdata/sample` has one test for each case it
knows; add yours there. Run `go test ./...` before you send a change, and
`go test -run TestWrite -update .` if you meant to change its output.

## License

[MIT](LICENSE)
