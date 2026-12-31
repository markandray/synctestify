package leftover

import (
	"sync/atomic"
	"time"
)

// Session expires after a while unless it's refreshed.
type Session struct {
	timer   *time.Timer
	expired atomic.Bool
}

func NewSession(lifetime time.Duration) *Session {
	s := &Session{}
	s.timer = time.AfterFunc(lifetime, s.expire)
	return s
}

func (s *Session) Refresh(lifetime time.Duration) { s.timer.Reset(lifetime) }

func (s *Session) expire() { s.expired.Store(true) }
