package leftover

import (
	"sync/atomic"
	"time"
)

// Session expires after a while.
type Session struct{ expired atomic.Bool }

func NewSession(lifetime time.Duration) *Session {
	s := &Session{}
	time.AfterFunc(lifetime, s.expire)
	return s
}

func (s *Session) expire() { s.expired.Store(true) }
