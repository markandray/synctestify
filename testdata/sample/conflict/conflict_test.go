package conflict

import (
	"testing"
	"time"
)

func synctest() {}

func TestConflict(t *testing.T) {
	synctest()
	time.Sleep(60 * time.Millisecond)
}
