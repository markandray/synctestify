package leftover

import (
	"testing"
	"time"
)

// This ends about two seconds before the timer fires, so expire is never
// called. Repeated in one process, a later run would still be going by then.
func TestNotExpired(t *testing.T) {
	s := NewSession(2 * time.Second)
	time.Sleep(100 * time.Millisecond)
	if s.expired.Load() {
		t.Error("expired too early")
	}
}
