package works

import (
	"context"
	"errors"
	"testing" // keep this comment
	"time"
)

var errTemporary = errors.New("temporary")

func failTimes(n int) func() error {
	return func() error {
		if n--; n >= 0 {
			return errTemporary
		}
		return nil
	}
}

func TestPlain(t *testing.T) {
	start := time.Now()
	if err := Retry(t.Context(), 20*time.Millisecond, failTimes(2)); err != nil {
		t.Fatal(err)
	}
	if got := time.Since(start); got < 60*time.Millisecond {
		t.Errorf("took %v, want at least 60ms", got)
	}
}

func TestParallelFirst(t *testing.T) {
	t.Parallel() // safe to overlap

	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()
	if err := Retry(ctx, time.Hour, failTimes(1)); !errors.Is(err, errTemporary) {
		t.Errorf("got %v", err)
	}
}

func TestParallelLater(t *testing.T) {
	const wait = 60 * time.Millisecond
	t.Parallel()
	if err := Retry(t.Context(), wait, failTimes(1)); err != nil {
		t.Fatal(err)
	}
}

func TestSubtests(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fails int
	}{
		{"one", 1},
		{"two", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := Retry(t.Context(), 60*time.Millisecond, failTimes(tt.fails)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("group", func(t *testing.T) {
		t.Run("nested", func(sub *testing.T) {
			time.Sleep(60 * time.Millisecond)
			sub.Log(`a raw
string	keeps its layout`)
		})
	})
}

func TestOneLine(t *testing.T) { time.Sleep(60 * time.Millisecond) }

func TestFast(t *testing.T) {
	if err := Retry(t.Context(), 0, failTimes(0)); err != nil {
		t.Fatal(err)
	}
}
