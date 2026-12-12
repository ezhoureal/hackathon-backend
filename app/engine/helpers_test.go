package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/marketdata/marketdatatest"
	"hackathon-backend/app/rule"
	"hackathon-backend/internal/store"
)

var t0 = time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// gatedClient blocks TimeSeries until gate is closed (or ctx ends).
type gatedClient struct {
	*marketdatatest.Client
	gate chan struct{}
}

func (g *gatedClient) TimeSeries(ctx context.Context, p marketdata.Priority, sym string, iv marketdata.Interval, n int) ([]marketdata.Candle, error) {
	select {
	case <-g.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Client.TimeSeries(ctx, p, sym, iv, n)
}

// harness runs an engine over a real store in a temp dir; restart() reopens the same file.
type harness struct {
	t      testing.TB
	path   string
	st     *store.Store
	repo   *rule.Repository
	eng    *Engine
	stream *marketdatatest.Stream
	client marketdata.Client
	clock  *clock
	cancel context.CancelFunc
	done   chan error
}

func newHarness(t testing.TB) *harness {
	t.Helper()
	h := &harness{t: t, path: filepath.Join(t.TempDir(), "engine.db"), clock: &clock{t: t0}}
	h.open()
	t.Cleanup(h.close)
	return h
}

func (h *harness) open() {
	st, err := store.Open(context.Background(), h.path, store.WriterOptions{
		OnFatal: func(err error) { h.t.Errorf("store fatal: %v", err) },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.st, h.repo = st, rule.NewRepository(st)
}

// start runs a fresh engine (a fresh fake stream each time, so refcounts are per engine).
func (h *harness) start() {
	h.t.Helper()
	h.stream = marketdatatest.NewStream(0)
	h.eng = New(Deps{Writer: h.st.Writer, State: h.st, Rules: h.repo, Client: h.client, Stream: h.stream, Now: h.clock.Now})
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan error, 1)
	go func() { h.done <- h.eng.Run(ctx) }()
	h.do(func() {}) // wait until boot is done
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	if err := <-h.done; err != nil {
		h.t.Errorf("Run: %v", err)
	}
	h.cancel = nil
}

func (h *harness) close() {
	h.stop()
	if h.st != nil {
		_ = h.st.Close()
		h.st = nil
	}
}

// restart simulates kill -9 + relaunch: everything committed survives, memory does not.
func (h *harness) restart() {
	h.t.Helper()
	h.close()
	h.open()
	h.start()
}

func (h *harness) do(f func()) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.eng.do(ctx, f); err != nil {
		h.t.Fatal(err)
	}
}

// addRule persists and activates a rule like the rule service does.
func (h *harness) addRule(id string, symbols []string, cond string) error {
	h.t.Helper()
	r := rule.Rule{ID: id, UserID: "u1", Name: id, Kind: "stream", Symbols: symbols, Condition: json.RawMessage(cond), CreatedAt: t0}
	if err := h.repo.Insert(context.Background(), r); err != nil {
		h.t.Fatal(err)
	}
	return h.eng.AddRule(context.Background(), r)
}

func (h *harness) mustAddRule(id string, symbols []string, cond string) {
	h.t.Helper()
	if err := h.addRule(id, symbols, cond); err != nil {
		h.t.Fatalf("AddRule %s: %v", id, err)
	}
}

type tk struct {
	sym   string
	price float64
	at    time.Duration // offset from t0
}

func ticks(ts ...tk) []marketdata.Tick {
	out := make([]marketdata.Tick, len(ts))
	for i, t := range ts {
		out[i] = marketdata.Tick{Symbol: t.sym, Price: t.price, At: t0.Add(t.at)}
	}
	return out
}

func (h *harness) eval(ts ...tk) {
	h.t.Helper()
	n, err := h.eng.ApplyEvalTicks(context.Background(), ticks(ts...))
	if err != nil || n != len(ts) {
		h.t.Fatalf("ApplyEvalTicks = %d, %v", n, err)
	}
}

// live sends WebSocket ticks and waits until they are processed and committed.
func (h *harness) live(ts ...tk) {
	h.t.Helper()
	for _, t := range ticks(ts...) {
		h.stream.Send(t)
	}
	h.sync()
}

func (h *harness) sync() {
	h.t.Helper()
	for len(h.stream.Ticks()) > 0 {
		time.Sleep(time.Millisecond)
	}
	h.do(func() {})
	if err := h.st.Writer.SubmitWait(context.Background(), store.WriteOp{}); err != nil {
		h.t.Fatal(err)
	}
}

type alertRow struct {
	rule, symbol string
	at           time.Time
	values       map[string]float64
}

func (h *harness) alerts() []alertRow {
	h.t.Helper()
	rows, err := h.st.Read.Query(`SELECT rule_id, symbol, triggered_at, "values" FROM alerts ORDER BY alert_seq`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []alertRow
	for rows.Next() {
		var a alertRow
		var at int64
		var vals string
		if err := rows.Scan(&a.rule, &a.symbol, &at, &vals); err != nil {
			h.t.Fatal(err)
		}
		a.at = store.FromNanos(at)
		if err := json.Unmarshal([]byte(vals), &a.values); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func (h *harness) alertsFor(ruleID string) []alertRow {
	var out []alertRow
	for _, a := range h.alerts() {
		if a.rule == ruleID {
			out = append(out, a)
		}
	}
	return out
}

func (h *harness) count(q string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.st.Read.QueryRow(q, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func wantTimes(t *testing.T, got []alertRow, want ...time.Duration) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d alerts %+v, want %d", len(got), got, len(want))
	}
	for i, a := range got {
		if !a.at.Equal(t0.Add(want[i])) {
			t.Errorf("alert %d triggered_at = %s, want %s", i, a.at, t0.Add(want[i]))
		}
	}
}

const (
	sec = time.Second
	ms  = time.Millisecond
	mnt = time.Minute
)

func ruleFor(id, sym, cond string) rule.Rule {
	return rule.Rule{ID: id, UserID: "u1", Name: id, Kind: "stream", Symbols: []string{sym}, Condition: json.RawMessage(cond), CreatedAt: t0}
}
