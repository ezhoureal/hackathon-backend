package news

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/rule"
	"hackathon-backend/internal/store"
)

const (
	newsEndpoint          = "press_releases"
	newsCreditBudgetPerMn = 120
	minPollInterval       = 60 * time.Second
	minPaceDelay          = 50 * time.Millisecond
)

// SeenLoader loads persisted news_seen rows at boot. *store.Store implements it.
type SeenLoader interface {
	ScanNewsSeen(ctx context.Context, fn func(store.NewsSeen) error) error
}

// AlertWriter submits atomic WriteOps to persistence. *store.Writer implements it.
type AlertWriter interface {
	Submit(ctx context.Context, op store.WriteOp) error
}

// NewsKey uniquely identifies a seen press release for a (rule, symbol) binding.
type NewsKey struct {
	RuleID string
	Symbol string
	ItemID string
}

// Worker polls /press_releases for all subscribed news rules and emits one alert per item.
type Worker struct {
	client marketdata.Client
	loader SeenLoader
	writer AlertWriter
	now    func() time.Time

	mu       sync.Mutex
	rules    map[string]rule.Rule
	bySymbol map[string]map[string]rule.Rule
	seen     map[NewsKey]struct{}
	cursor   int
}

// New constructs a Worker. now defaults to time.Now if nil.
func New(client marketdata.Client, loader SeenLoader, writer AlertWriter, now func() time.Time) *Worker {
	if now == nil {
		now = time.Now
	}
	return &Worker{
		client:   client,
		loader:   loader,
		writer:   writer,
		now:      now,
		rules:    make(map[string]rule.Rule),
		bySymbol: make(map[string]map[string]rule.Rule),
		seen:     make(map[NewsKey]struct{}),
	}
}

// Load restores persisted news_seen state and registers initial news rules.
func (w *Worker) Load(ctx context.Context, rules []rule.Rule) error {
	loadedSeen := make(map[NewsKey]struct{})
	if w.loader != nil {
		if err := w.loader.ScanNewsSeen(ctx, func(n store.NewsSeen) error {
			loadedSeen[NewsKey{RuleID: n.RuleID, Symbol: n.Symbol, ItemID: n.ItemID}] = struct{}{}
			return nil
		}); err != nil {
			return err
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = loadedSeen
	for _, r := range rules {
		if r.Kind != "" && r.Kind != "news" {
			continue
		}
		w.addRuleLocked(r)
	}
	return nil
}

// AddRule registers a news rule for polling.
func (w *Worker) AddRule(_ context.Context, r rule.Rule) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.addRuleLocked(r)
	return nil
}

func (w *Worker) addRuleLocked(r rule.Rule) {
	if _, exists := w.rules[r.ID]; exists {
		w.removeRuleLocked(r.ID)
	}
	w.rules[r.ID] = r
	for _, sym := range r.Symbols {
		m, ok := w.bySymbol[sym]
		if !ok {
			m = make(map[string]rule.Rule)
			w.bySymbol[sym] = m
		}
		m[r.ID] = r
	}
}

// RemoveRule unregisters a news rule and prunes its in-memory seen set.
func (w *Worker) RemoveRule(_ context.Context, ruleID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.removeRuleLocked(ruleID)
	return nil
}

func (w *Worker) removeRuleLocked(ruleID string) {
	r, ok := w.rules[ruleID]
	if !ok {
		return
	}
	delete(w.rules, ruleID)
	for _, sym := range r.Symbols {
		if m, exists := w.bySymbol[sym]; exists {
			delete(m, ruleID)
			if len(m) == 0 {
				delete(w.bySymbol, sym)
			}
		}
	}
	for k := range w.seen {
		if k.RuleID == ruleID {
			delete(w.seen, k)
		}
	}
}

// PollOnce fetches /press_releases for symbol once and emits alerts for all unseen items
// published at or after each subscribed rule's CreatedAt.
func (w *Worker) PollOnce(ctx context.Context, symbol string) error {
	rules := w.rulesForSymbol(symbol)
	if len(rules) == 0 {
		return nil
	}

	raw, err := w.client.Endpoint(ctx, marketdata.Background, newsEndpoint, symbol)
	if err != nil {
		if errors.Is(err, marketdata.ErrNoData) {
			return nil
		}
		return err
	}

	items, err := parsePressReleases(symbol, raw)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}

	now := w.now().UTC()
	var alerts []store.Alert
	var keys []NewsKey

	w.mu.Lock()
	// Re-check current rules and seen set under lock.
	active := w.bySymbol[symbol]
	for _, r := range active {
		for _, it := range items {
			if !r.CreatedAt.IsZero() && it.PublishedAt.Before(r.CreatedAt) {
				continue
			}
			k := NewsKey{RuleID: r.ID, Symbol: symbol, ItemID: it.ID}
			if _, ok := w.seen[k]; ok {
				continue
			}
			trig := it.PublishedAt
			if trig.After(now) {
				trig = now
			}
			alerts = append(alerts, store.Alert{
				RuleID:      r.ID,
				UserID:      r.UserID,
				Symbol:      symbol,
				TriggeredAt: trig,
				Values:      itemValues(it),
				NewsItemID:  it.ID,
			})
			keys = append(keys, k)
		}
	}
	w.mu.Unlock()

	if len(alerts) == 0 {
		return nil
	}

	done := make(chan error, 1)
	if err := w.writer.Submit(ctx, store.WriteOp{
		Alerts: alerts,
		Done:   done,
	}); err != nil {
		return err
	}
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}

	w.mu.Lock()
	for _, k := range keys {
		if _, exists := w.rules[k.RuleID]; exists {
			w.seen[k] = struct{}{}
		}
	}
	w.mu.Unlock()

	return nil
}

func (w *Worker) rulesForSymbol(symbol string) []rule.Rule {
	w.mu.Lock()
	defer w.mu.Unlock()
	m := w.bySymbol[symbol]
	if len(m) == 0 {
		return nil
	}
	out := make([]rule.Rule, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	return out
}

func (w *Worker) nextSymbol() (symbol string, total int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	total = len(w.bySymbol)
	if total == 0 {
		return "", 0
	}
	syms := make([]string, 0, total)
	for s := range w.bySymbol {
		syms = append(syms, s)
	}
	sort.Strings(syms)
	if w.cursor >= len(syms) {
		w.cursor = 0
	}
	symbol = syms[w.cursor]
	w.cursor = (w.cursor + 1) % len(syms)
	return symbol, total
}

// AdaptiveInterval returns the per-symbol poll period capped at newsCreditBudgetPerMn credits/min.
func AdaptiveInterval(numSymbols int) time.Duration {
	if numSymbols <= newsCreditBudgetPerMn {
		return minPollInterval
	}
	return time.Duration(numSymbols) * time.Minute / newsCreditBudgetPerMn
}

// PaceDelay returns the delay between consecutive single-symbol polls.
func PaceDelay(numSymbols int) time.Duration {
	if numSymbols <= 0 {
		return minPollInterval
	}
	d := AdaptiveInterval(numSymbols) / time.Duration(numSymbols)
	if d < minPaceDelay {
		return minPaceDelay
	}
	return d
}

// Run polls subscribed symbols round-robin on Lane 3 until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	for {
		sym, total := w.nextSymbol()
		if sym != "" {
			if err := w.PollOnce(ctx, sym); err != nil && ctx.Err() == nil {
				slog.Warn("news poll failed", "symbol", sym, "err", err)
			}
		}

		delay := PaceDelay(total)
		if total == 0 {
			delay = 500 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
