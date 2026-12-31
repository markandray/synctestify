package refuses

import (
	"net"
	"os/exec"
	"sync"
	"testing"
	"time"
)

const pause = 80 * time.Millisecond

func TestNetwork(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		time.Sleep(pause)
		conn.Write([]byte("x"))
		conn.Close()
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestMutex(t *testing.T) {
	var mu sync.Mutex
	mu.Lock()
	go func() {
		time.Sleep(pause)
		mu.Unlock()
	}()
	mu.Lock()
}

func TestProcess(t *testing.T) {
	if err := exec.Command("sleep", "0.1").Run(); err != nil {
		t.Skip(err)
	}
}

var shared = make(chan bool)

func init() {
	go func() {
		for range shared {
			time.Sleep(pause)
			shared <- true
		}
	}()
}

func TestSharedChannel(t *testing.T) {
	shared <- true
	<-shared
}

func TestLeak(t *testing.T) {
	go func() { select {} }()
	time.Sleep(pause)
}

func TestPolls(t *testing.T) {
	for start := time.Now(); time.Since(start) < pause; {
	}
}

func TestCPU(t *testing.T) {
	sum := 0
	for i := range 200_000_000 {
		sum += i % 7
	}
	if sum == 0 {
		t.Fatal(sum)
	}
}

func TestSkipsItself(t *testing.T) {
	time.Sleep(pause)
	if time.Now().Year() < 2020 {
		t.Skip("clock isn't set")
	}
}

func TestLosesCoverage(t *testing.T) {
	time.Sleep(pause)
	if Year(time.Now()) == "" {
		t.Fatal("empty")
	}
}

func TestWallClock(t *testing.T) {
	time.Sleep(pause)
	if y := time.Now().Year(); y < 2020 {
		t.Errorf("year is %d", y)
	}
}

func named(t *testing.T) { time.Sleep(pause) }

func TestNamedSubtest(t *testing.T) { t.Run("named", named) }

func inSubtest(t *testing.T, f func()) { t.Run("helper", func(*testing.T) { f() }) }

func TestHelperSubtest(t *testing.T) { inSubtest(t, func() { time.Sleep(pause) }) }

func setup(t *testing.T) { t.Parallel() }

func TestHelperParallel(t *testing.T) {
	setup(t)
	time.Sleep(pause)
}

func TestDeadline(t *testing.T) {
	t.Deadline()
	time.Sleep(pause)
}

func TestUnnamedParam(*testing.T) { time.Sleep(pause) }

var ran bool

func TestNeedsNeighbor1(t *testing.T) { ran = true }

func TestNeedsNeighbor2(t *testing.T) {
	time.Sleep(pause)
	if !ran {
		t.Fatal("TestNeedsNeighbor1 didn't run")
	}
}
