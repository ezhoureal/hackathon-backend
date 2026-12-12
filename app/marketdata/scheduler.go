package marketdata

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// ErrQueueFull is returned when a scheduler lane already holds its maximum number of waiting calls.
var ErrQueueFull = errors.New("twelve data request queue is full")

const numLanes = 3

// ticket is one call waiting for a credit.
type ticket struct {
	lane    Priority
	ready   chan struct{} // closed when granted
	elem    *list.Element // nil when not queued
	granted bool
}

// scheduler is the minute-aligned credit bucket with priority lanes (D10). A lane may grant only
// while the minute's usage is below its ceiling, which reserves headroom for better lanes.
type scheduler struct {
	clock Clock

	mu       sync.Mutex
	limit    int
	ceil     [numLanes]int
	maxDepth [numLanes]int
	window   time.Time // start of the current minute (UTC)
	used     int
	blocked  time.Time // 429: no grants before this instant
	lanes    [numLanes]*list.List
	wake     chan struct{}
}

func newScheduler(clock Clock, limit int) *scheduler {
	s := &scheduler{
		clock:    clock,
		limit:    limit,
		ceil:     [numLanes]int{limit, limit * 560 / 600, limit * 480 / 600},
		maxDepth: [numLanes]int{1000, 5000, 20000},
		wake:     make(chan struct{}, 1),
	}
	for i := range s.lanes {
		s.lanes[i] = list.New()
	}
	return s
}

func clampLane(p Priority) Priority {
	if p < Interactive {
		return Interactive
	}
	if p > Background {
		return Background
	}
	return p
}

func (s *scheduler) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// enqueue queues t in its lane (at the front when retrying after a 429).
func (s *scheduler) enqueue(t *ticket, front bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.lanes[t.lane]
	if !front && l.Len() >= s.maxDepth[t.lane] {
		return ErrQueueFull
	}
	t.granted = false
	t.ready = make(chan struct{})
	if front {
		t.elem = l.PushFront(t)
	} else {
		t.elem = l.PushBack(t)
	}
	s.grantLocked()
	s.kick()
	return nil
}

// cancel removes a queued ticket. It reports false if the ticket was already granted.
func (s *scheduler) cancel(t *ticket) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.granted {
		return false
	}
	if t.elem != nil {
		s.lanes[t.lane].Remove(t.elem)
		t.elem = nil
	}
	return true
}

// raise moves a queued ticket to a better lane.
func (s *scheduler) raise(t *ticket, p Priority) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p >= t.lane {
		return
	}
	if t.elem == nil || t.granted {
		t.lane = p
		return
	}
	s.lanes[t.lane].Remove(t.elem)
	t.lane = p
	t.elem = s.lanes[p].PushBack(t)
	s.grantLocked()
}

// observe syncs with the server's accounting from the credit headers of a response.
func (s *scheduler) observe(used, left int, haveUsed, haveLeft bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollLocked()
	if haveUsed && used > s.used {
		s.used = used
	}
	if haveLeft && left <= 0 && s.used < s.limit {
		s.used = s.limit
	}
}

// rateLimited handles a 429: nothing is granted before the next minute boundary.
func (s *scheduler) rateLimited() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollLocked()
	s.used = s.limit
	until := s.window.Add(time.Minute + 250*time.Millisecond)
	if until.After(s.blocked) {
		s.blocked = until
	}
}

func (s *scheduler) rollLocked() {
	w := s.clock.Now().UTC().Truncate(time.Minute)
	if w.After(s.window) {
		s.window = w
		s.used = 0
	}
}

// grantLocked grants as many tickets as the minute allows, best lane first.
func (s *scheduler) grantLocked() {
	s.rollLocked()
	if s.clock.Now().Before(s.blocked) {
		return
	}
	for lane := range numLanes {
		l := s.lanes[lane]
		for l.Len() > 0 && s.used < s.ceil[lane] {
			t := l.Remove(l.Front()).(*ticket)
			t.elem = nil
			t.granted = true
			s.used++
			close(t.ready)
		}
	}
}

// nextWakeLocked returns how long the dispatcher may sleep, or 0 for "until kicked".
func (s *scheduler) nextWakeLocked() time.Duration {
	waiting := false
	for _, l := range s.lanes {
		if l.Len() > 0 {
			waiting = true
		}
	}
	if !waiting {
		return 0
	}
	now := s.clock.Now()
	at := s.window.Add(time.Minute)
	if s.blocked.After(now) {
		at = s.blocked
	}
	if d := at.Sub(now); d > 0 {
		return d
	}
	return time.Millisecond
}

// run is the dispatcher: it refills at each minute boundary and grants waiting tickets.
func (s *scheduler) run(ctx context.Context) {
	for {
		s.mu.Lock()
		s.grantLocked()
		d := s.nextWakeLocked()
		s.mu.Unlock()
		var timer <-chan time.Time
		if d > 0 {
			timer = s.clock.After(d)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-timer:
		}
	}
}

// wait blocks until t is granted or ctx ends. On ctx end it removes t from the queue; if t was
// granted concurrently it reports success anyway (the credit is spent, so use it).
func (s *scheduler) wait(ctx context.Context, t *ticket) error {
	select {
	case <-t.ready:
		return nil
	case <-ctx.Done():
		if s.cancel(t) {
			return ctx.Err()
		}
		return nil
	}
}

// depth reports waiting tickets per lane (for tests and logs).
func (s *scheduler) depth() [numLanes]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var d [numLanes]int
	for i, l := range s.lanes {
		d[i] = l.Len()
	}
	return d
}
