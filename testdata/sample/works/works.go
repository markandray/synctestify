package works

import (
	"context"
	"time"
)

// Retry calls f until it succeeds, waiting twice as long after each failure.
func Retry(ctx context.Context, wait time.Duration, f func() error) error {
	for {
		err := f()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
			wait *= 2
		}
	}
}
