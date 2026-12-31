package leftover

import (
	"testing"
	"time"
)

// This ends while the timer is still running, so expire is never called.
func TestRefresh(t *testing.T) {
	s := NewSession(200 * time.Millisecond)
	time.Sleep(120 * time.Millisecond)
	s.Refresh(200 * time.Millisecond)
	time.Sleep(120 * time.Millisecond)
	if s.expired.Load() {
		t.Error("expired in spite of the refresh")
	}
}
