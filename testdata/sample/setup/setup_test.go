package setup

import (
	"os/exec"
	"sync"
	"testing"
	"time"
)

// setup takes real time, but only once per process.
var setup = sync.OnceValue(func() error { return exec.Command("sleep", "0.1").Run() })

func TestSetupOnce(t *testing.T) {
	if err := setup(); err != nil {
		t.Skip(err)
	}
	time.Sleep(400 * time.Millisecond)
}
