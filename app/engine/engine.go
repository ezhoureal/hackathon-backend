// Package engine is the stream engine core (design 05): one goroutine owns every stream symbol's
// candles, indicator banks, (prev, cur) snapshots and rule bindings. Live WebSocket ticks,
// /eval/ticks batches, rule add/remove, warm-up results and wall-clock candle closes are all
// messages into that loop (D1), so live and EVAL ticks share one code path (onTick).
package engine

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/rule"
	"hackathon-backend/internal/store"
)

// Tunables fixed by the design (05 §5, §8, C10, C11).
const (
	// Grace is how long after a wall-clock boundary live candles of quiet symbols are closed (L10).
	Grace = 250 * time.Millisecond
	// MaxBatchTicks caps one /eval/ticks request.
	MaxBatchTicks = 20_000
	// MaxEvalSymbols caps EVAL: symbols held in memory. Unbound ones are evicted to disk (LRU)
	// to make room, so only symbols with rules, or in one request, count against it.
	MaxEvalSymbols = 1_000
	// EvalIdle is how long an EVAL: symbol without rules stays in memory after its last use.
	EvalIdle = 10 * time.Minute
	// EvalPrefix marks symbols fed only by /eval/ticks.
	EvalPrefix = "EVAL:"

	futureSkew   = time.Minute      // live ticks further ahead of the wall clock are dropped
	warmRetryMin = 30 * time.Second // first warm-up retry delay, doubled up to warmRetryMax
	warmRetryMax = 10 * time.Minute
	ctrlBuffer   = 256
)

// streamIntervals are the intraday intervals the engine builds candles for, shortest first.
// EVAL: symbols always build all of them (05 C10); live symbols only those their rules use.
var streamIntervals = []marketdata.Interval{marketdata.Min1, marketdata.Min5, marketdata.Hour1}

// ErrStopped is returned by calls made after Run has returned.
var ErrStopped = errors.New("engine: stopped")

// Writer is the part of *store.Writer the engine uses.
type Writer interface {
	Submit(ctx context.Context, op store.WriteOp) error
	SubmitWait(ctx context.Context, op store.WriteOp) error
}

// StateReader is the part of *store.Store read at boot and when an EVAL: symbol is restored.
type StateReader interface {
	LoadRuleStates(ctx context.Context) ([]store.RuleState, error)
	EvalState(ctx context.Context, symbol string) (store.EvalSymbolState, bool, error)
	Candles(ctx context.Context, symbol, interval string, limit int) ([]store.CandleRow, error)
}

// RuleSource lists every persisted rule at boot (*rule.Repository).
type RuleSource interface {
	All(ctx context.Context) ([]rule.Rule, error)
}

// Deps are the engine's collaborators.
type Deps struct {
	Writer Writer
	State  StateReader
	Rules  RuleSource
	Client marketdata.Client // warm-up and gap backfill; nil: live series warm from local candles only
	Stream marketdata.Stream // live ticks; nil: no live stream
	Now    func() time.Time  // default time.Now
	Log    *slog.Logger      // default slog.Default()
}

// Engine is the single-loop stream engine. Create with New, start with Run; the public methods
// are safe for concurrent use and block until the loop has handled them.
type Engine struct {
	d       Deps
	now     func() time.Time
	log     *slog.Logger
	ctrl    chan func()
	stopped chan struct{}

	// Owned by the loop goroutine.
	ctx     context.Context
	symbols map[string]*symState
	rules   map[string]*ruleEntry
	nEval   int
	seq     uint64 // step counter: a binding is evaluated at most once per step
	out     pending
}

// New returns an engine; nothing runs until Run.
func New(d Deps) *Engine {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Engine{
		d:       d,
		now:     d.Now,
		log:     d.Log.With("component", "engine"),
		ctrl:    make(chan func(), ctrlBuffer),
		stopped: make(chan struct{}),
		symbols: map[string]*symState{},
		rules:   map[string]*ruleEntry{},
	}
}

// Run restores state from the store (restart sequence, 05 §10), then runs the loop until ctx is
// done. Calls made before Run queue and are handled once the loop starts (L9).
func (e *Engine) Run(ctx context.Context) error {
	defer close(e.stopped)
	e.ctx = ctx
	if err := e.load(ctx); err != nil {
		return err
	}
	e.start()

	var ticks <-chan marketdata.Tick
	if e.d.Stream != nil {
		ticks = e.d.Stream.Ticks()
	}
	timer := time.NewTimer(e.untilNextClose())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case t, ok := <-ticks:
			if !ok {
				ticks = nil
				continue
			}
			e.onLiveTick(t)
		case f := <-e.ctrl:
			f()
		case <-timer.C:
			e.onTimer()
			e.evictIdle(e.now())
			timer.Reset(e.untilNextClose())
		}
		e.flush()
	}
}

// AddRule activates a stream rule. Daily rules are ignored: app/daily runs them (L3).
// Client-fixable rejections (WebSocket cap, EVAL symbol cap) are rule.Reject errors.
func (e *Engine) AddRule(ctx context.Context, r rule.Rule) error {
	entry, err := newRuleEntry(r)
	if err != nil {
		return rule.Reject(err.Error())
	}
	if entry == nil {
		return nil
	}
	var res error
	if err := e.do(ctx, func() { res = e.addRule(entry, nil, false) }); err != nil {
		return err
	}
	return res
}

// RemoveRule stops evaluating a rule. Idempotent; when it returns every alert of the rule is
// already queued to the writer.
func (e *Engine) RemoveRule(ctx context.Context, ruleID string) error {
	return e.do(ctx, func() { e.removeRule(ruleID) })
}

// do runs f on the loop and waits for it.
func (e *Engine) do(ctx context.Context, f func()) error {
	done := make(chan struct{})
	select {
	case e.ctrl <- func() { f(); close(done) }:
	case <-ctx.Done():
		return ctx.Err()
	case <-e.stopped:
		return ErrStopped
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-e.stopped:
		return ErrStopped
	}
}

// post hands f to the loop from a background goroutine without ever leaking it.
func (e *Engine) post(f func()) {
	select {
	case e.ctrl <- f:
	case <-e.ctx.Done():
	}
}

// pending collects the writes of one loop message; it becomes one WriteOp, so an alert and its
// was_true flip always commit together (D3).
type pending struct {
	alerts  []store.Alert
	trans   []store.StateTransition
	candles []store.CandleRow
}

func (p *pending) take() (store.WriteOp, bool) {
	op := store.WriteOp{Alerts: p.alerts, Transitions: p.trans, Candles: p.candles}
	*p = pending{}
	return op, len(op.Alerts)+len(op.Transitions)+len(op.Candles) > 0
}

// flush submits the live writes of the last message (group-committed by the writer).
func (e *Engine) flush() {
	op, ok := e.out.take()
	if !ok {
		return
	}
	if err := e.d.Writer.Submit(e.ctx, op); err != nil && e.ctx.Err() == nil {
		e.log.Error("submit write", "err", err)
	}
}

// untilNextClose is the wait until the next minute boundary plus Grace; every stream interval is
// a multiple of a minute.
func (e *Engine) untilNextClose() time.Duration {
	n := e.now()
	next := n.Add(-Grace).Truncate(time.Minute).Add(time.Minute + Grace)
	return max(next.Sub(n), time.Millisecond)
}
