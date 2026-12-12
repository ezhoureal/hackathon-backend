package daily

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"hackathon-backend/app/backtest"
	"hackathon-backend/app/condition"
	"hackathon-backend/app/marketdata"
)

// Config of the worker. Rules, Sink and Data are required.
type Config struct {
	Rules RuleSource
	Sink  Sink
	Data  marketdata.Client
	Clock Clock // default: wall clock
	// Markets to schedule; default backtest.Markets(). Symbols are assigned with backtest.MarketOf.
	Markets []backtest.Market
	// Delay after a market's candle closes before its run (the API needs a moment); default 5m.
	Delay time.Duration
	// RetryDelay after a failed pass; default 1m.
	RetryDelay time.Duration
	Parallel   int // concurrent symbol loads; default 8
	Log        *slog.Logger
}

// Worker is the daily scheduler. Run it in one goroutine.
type Worker struct{ cfg Config }

// New fills defaults and returns a worker.
func New(cfg Config) *Worker {
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	if cfg.Markets == nil {
		cfg.Markets = backtest.Markets()
	}
	if cfg.Delay == 0 {
		cfg.Delay = 5 * time.Minute
	}
	if cfg.RetryDelay == 0 {
		cfg.RetryDelay = time.Minute
	}
	if cfg.Parallel == 0 {
		cfg.Parallel = 8
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Worker{cfg: cfg}
}

// NextRun is the first scheduled run of market m strictly after now: the close of a
// daily candle plus delay.
func NextRun(m backtest.Market, delay time.Duration, now time.Time) time.Time {
	local := now.In(m.Loc)
	for d := -2; ; d++ {
		at := m.ClosesAt(local.AddDate(0, 0, d)).Add(delay)
		if at.After(now) {
			return at
		}
	}
}

// Run evaluates every market once at start (catch-up after a restart; passes are
// idempotent), then each market at its NextRun, until ctx is done. A failed pass is
// retried after RetryDelay.
func (w *Worker) Run(ctx context.Context) error {
	c := w.cfg.Clock
	due := make([]time.Time, len(w.cfg.Markets))
	for i := range due {
		due[i] = c.Now() // catch-up pass
	}
	for {
		now := c.Now()
		next := time.Time{}
		for i, m := range w.cfg.Markets {
			if !due[i].After(now) {
				if _, err := w.RunOnce(ctx, m); err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					w.cfg.Log.Error("daily pass failed", "market", m.Name, "err", err)
					due[i] = now.Add(w.cfg.RetryDelay)
				} else {
					due[i] = NextRun(m, w.cfg.Delay, c.Now())
				}
			}
			if next.IsZero() || due[i].Before(next) {
				next = due[i]
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.After(next.Sub(c.Now())):
		}
	}
}

// Summary describes one pass.
type Summary struct {
	Market              string
	Symbols, Bindings   int
	Fired, Reset, Stale int // Stale: bindings skipped because the symbol's candles failed to load
}

// RunOnce runs one pass for market m: load the daily data of every symbol of m that a
// daily rule uses, evaluate each binding on (prev, cur) = its last two closed bars, and
// commit all firings and state changes at once. Unknown leaves a binding untouched.
func (w *Worker) RunOnce(ctx context.Context, m backtest.Market) (Summary, error) {
	sum := Summary{Market: m.Name}
	rules, states, err := w.cfg.Rules.DailyRules(ctx)
	if err != nil {
		return sum, fmt.Errorf("list daily rules: %w", err)
	}
	needs := map[string]backtest.Need{}
	for _, r := range rules {
		if !r.Deps.Daily() {
			continue
		}
		for _, sym := range r.Symbols {
			if backtest.MarketOf(sym).Name == m.Name {
				n := needs[sym]
				n.Add(r.Deps)
				needs[sym] = n
			}
		}
	}
	sum.Symbols = len(needs)
	if len(needs) == 0 {
		return sum, nil
	}
	data := backtest.LoadAll(ctx, w.cfg.Data, marketdata.Background, needs, w.cfg.Clock.Now(), w.cfg.Parallel)
	if ctx.Err() != nil {
		return sum, ctx.Err()
	}
	for sym, sd := range data {
		if sd.Err != nil {
			w.cfg.Log.Warn("daily data unavailable; bindings keep their state", "symbol", sym, "err", sd.Err)
		}
		for _, e := range sd.Partial {
			w.cfg.Log.Warn("daily value unavailable; dependent comparisons are unknown", "symbol", sym, "err", e)
		}
	}

	var ts []Transition
	var as []Alert
	for _, r := range rules {
		if !r.Deps.Daily() {
			continue
		}
		seen := map[string]bool{}
		for _, sym := range r.Symbols {
			sd, ok := data[sym]
			if !ok || seen[sym] {
				continue
			}
			seen[sym] = true
			sum.Bindings++
			if sd.Err != nil || len(sd.Bars) == 0 {
				sum.Stale++
				continue
			}
			n := len(sd.Bars)
			cur := &sd.Bars[n-1].Snap
			var prev *condition.Snapshot
			if n > 1 {
				prev = &sd.Bars[n-2].Snap
			}
			date, err := time.Parse(backtest.DateLayout, sd.Bars[n-1].Date)
			if err != nil {
				return sum, err
			}
			key := Key{RuleID: r.ID, Symbol: sym}
			st := states[key]
			fire, next := condition.Edge(st.WasTrue, r.Cond.Eval(prev, cur, sd.Fields, sym))
			switch {
			case fire:
				seq := st.FireSeq + 1
				ts = append(ts, Transition{RuleID: r.ID, Symbol: sym, WasTrue: true, FireSeq: seq, At: date})
				as = append(as, Alert{RuleID: r.ID, UserID: r.UserID, Symbol: sym, FireSeq: seq, TriggeredAt: date,
					Values: r.Cond.Values(cur, sd.Fields, sym)})
				sum.Fired++
			case next != st.WasTrue:
				ts = append(ts, Transition{RuleID: r.ID, Symbol: sym, WasTrue: next, FireSeq: st.FireSeq, At: date})
				sum.Reset++
			}
		}
	}
	if len(ts) > 0 {
		if err := w.cfg.Sink.Commit(ctx, ts, as); err != nil {
			return sum, fmt.Errorf("commit daily pass: %w", err)
		}
	}
	w.cfg.Log.Info("daily pass done", "market", sum.Market, "symbols", sum.Symbols, "bindings", sum.Bindings,
		"fired", sum.Fired, "reset", sum.Reset, "stale", sum.Stale)
	return sum, nil
}
