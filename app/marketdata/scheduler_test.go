package marketdata

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newTicket(p Priority) *ticket { return &ticket{lane: p} }

func granted(t *ticket) bool {
	select {
	case <-t.ready:
		return true
	default:
		return false
	}
}

func TestSchedulerLanesAndCeilings(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 10, 0, time.UTC))
	s := newScheduler(clk, 10) // ceilings 10 / 9 / 8
	var bg []*ticket
	for range 10 {
		tk := newTicket(Background)
		if err := s.enqueue(tk, false); err != nil {
			t.Fatal(err)
		}
		bg = append(bg, tk)
	}
	n := 0
	for _, tk := range bg {
		if granted(tk) {
			n++
		}
	}
	if n != 8 {
		t.Fatalf("background granted %d, want 8 (ceiling)", n)
	}
	w1, w2 := newTicket(Warmup), newTicket(Warmup)
	_ = s.enqueue(w1, false)
	_ = s.enqueue(w2, false)
	if !granted(w1) || granted(w2) {
		t.Fatalf("warmup: want first granted (9/9), second waiting")
	}
	i1, i2 := newTicket(Interactive), newTicket(Interactive)
	_ = s.enqueue(i1, false)
	_ = s.enqueue(i2, false)
	if !granted(i1) || granted(i2) {
		t.Fatalf("interactive: want first granted (10/10), second waiting")
	}

	// Next minute: interactive first, then warmup, then background up to the ceilings.
	clk.Advance(time.Minute)
	s.mu.Lock()
	s.grantLocked()
	s.mu.Unlock()
	if !granted(i2) || !granted(w2) || !granted(bg[8]) || !granted(bg[9]) {
		t.Fatalf("after rollover every waiting ticket should be granted")
	}
}

func TestScheduler429BlocksUntilNextMinute(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 30, 0, time.UTC))
	s := newScheduler(clk, 600)
	s.rateLimited()
	tk := newTicket(Interactive)
	_ = s.enqueue(tk, true)
	if granted(tk) {
		t.Fatal("granted during the 429 block")
	}
	clk.Set(time.Date(2026, 12, 12, 12, 1, 0, 100e6, time.UTC))
	s.mu.Lock()
	s.grantLocked()
	if d := s.nextWakeLocked(); d != 150*time.Millisecond {
		t.Errorf("next wake = %v, want 150ms (boundary + 250ms)", d)
	}
	s.mu.Unlock()
	if granted(tk) {
		t.Fatal("granted before boundary + 250ms")
	}
	clk.Advance(200 * time.Millisecond)
	s.mu.Lock()
	s.grantLocked()
	s.mu.Unlock()
	if !granted(tk) {
		t.Fatal("not granted after the block")
	}
}

func TestSchedulerHeadersRaiseUsage(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	s := newScheduler(clk, 600)
	s.observe(595, 15, true, true)
	s.observe(10, 0, true, false) // never lowers
	if s.used != 595 {
		t.Fatalf("used = %d, want 595", s.used)
	}
	s.observe(0, 0, false, true) // nothing left → full
	if s.used != 600 {
		t.Fatalf("used = %d, want 600", s.used)
	}
}

func TestSchedulerQueueFullAndCancel(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	s := newScheduler(clk, 600)
	s.maxDepth[Background] = 1
	s.observe(600, 0, true, true)
	a := newTicket(Background)
	if err := s.enqueue(a, false); err != nil {
		t.Fatal(err)
	}
	if err := s.enqueue(newTicket(Background), false); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("err = %v, want ErrQueueFull", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.wait(ctx, a); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait = %v, want canceled", err)
	}
	if d := s.depth(); d[Background] != 0 {
		t.Fatalf("canceled ticket still queued: %v", d)
	}
	clk.Advance(time.Minute)
	s.mu.Lock()
	s.grantLocked()
	used := s.used
	s.mu.Unlock()
	if used != 0 {
		t.Fatalf("canceled ticket consumed a credit")
	}
}
