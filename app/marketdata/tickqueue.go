package marketdata

import (
	"context"
	"sync"
)

// tickQueue sits between the WebSocket reader and the engine's tick channel. Push never blocks.
// Ticks go to a bounded FIFO; when it is full, ticks conflate to the latest one per symbol until
// the backlog drains. While any conflated tick is pending, new ticks conflate as well, so every
// conflated tick is newer than every FIFO tick of its symbol and per-symbol order is kept.
//
// Trade-off: conflation can hide a crosses_* that goes up and back down between kept ticks. It
// only starts after len(FIFO)+cap(out) ticks of backlog, i.e. after the engine has stalled for
// tens of seconds, and every dropped tick is counted.
type tickQueue struct {
	mu        sync.Mutex
	ring      []Tick
	head, n   int
	latest    map[string]Tick
	order     []string // symbols in latest, first conflated first
	conflated uint64   // ticks dropped by conflation
	signal    chan struct{}
}

func newTickQueue(size int) *tickQueue {
	return &tickQueue{ring: make([]Tick, size), latest: map[string]Tick{}, signal: make(chan struct{}, 1)}
}

// Push adds a tick and reports whether an older tick was dropped to make room.
func (q *tickQueue) Push(t Tick) (dropped bool) {
	q.mu.Lock()
	if len(q.latest) == 0 && q.n < len(q.ring) {
		q.ring[(q.head+q.n)%len(q.ring)] = t
		q.n++
	} else {
		if _, ok := q.latest[t.Symbol]; ok {
			q.conflated++
			dropped = true
		} else {
			q.order = append(q.order, t.Symbol)
		}
		q.latest[t.Symbol] = t
	}
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
	return dropped
}

func (q *tickQueue) pop() (Tick, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.n > 0 {
		t := q.ring[q.head]
		q.ring[q.head] = Tick{}
		q.head = (q.head + 1) % len(q.ring)
		q.n--
		return t, true
	}
	if len(q.order) > 0 {
		sym := q.order[0]
		q.order = q.order[1:]
		t := q.latest[sym]
		delete(q.latest, sym)
		if len(q.order) == 0 {
			q.order = nil
		}
		return t, true
	}
	return Tick{}, false
}

func (q *tickQueue) dropped() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.conflated
}

// forward moves ticks to out until ctx ends; only this goroutine blocks on the engine.
func (q *tickQueue) forward(ctx context.Context, out chan<- Tick) {
	for {
		t, ok := q.pop()
		if !ok {
			select {
			case <-q.signal:
				continue
			case <-ctx.Done():
				return
			}
		}
		select {
		case out <- t:
		case <-ctx.Done():
			return
		}
	}
}
