package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openTest(t *testing.T, opts WriterOptions) *Store {
	t.Helper()
	if opts.OnFatal == nil {
		opts.OnFatal = func(err error) { t.Errorf("unexpected OnFatal: %v", err) }
	}
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func count(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.Read.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var t0 = time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)

func TestReopenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	for range 2 {
		s, err := Open(context.Background(), path, WriterOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var v int
		if err := s.Read.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
			t.Fatalf("user_version = %d, %v", v, err)
		}
		var mode string
		if err := s.Read.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal_mode = %q, %v", mode, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAlertBumpsFireSeqAndStampsDetectedAt(t *testing.T) {
	var clock atomic.Int64
	clock.Store(t0.Add(time.Minute).UnixNano())
	s := openTest(t, WriterOptions{Now: func() time.Time { return time.Unix(0, clock.Load()) }})
	ctx := context.Background()

	fire := func(at time.Time) {
		t.Helper()
		err := s.Writer.SubmitWait(ctx, WriteOp{
			Transitions: []StateTransition{{RuleID: "r1", Symbol: "EVAL:A", WasTrue: true, At: at}},
			Alerts:      []Alert{{RuleID: "r1", UserID: "u1", Symbol: "EVAL:A", TriggeredAt: at, Values: json.RawMessage(`{"price":1}`)}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reset := func(at time.Time) {
		t.Helper()
		if err := s.Writer.SubmitWait(ctx, WriteOp{Transitions: []StateTransition{{RuleID: "r1", Symbol: "EVAL:A", At: at}}}); err != nil {
			t.Fatal(err)
		}
	}
	// Same triggered_at twice (L4: must not be deduped). The clock goes backwards between the two:
	// detected_at must still be monotonic.
	fire(t0)
	reset(t0)
	clock.Store(t0.UnixNano())
	fire(t0)

	if n := count(t, s, `SELECT count(*) FROM alerts`); n != 2 {
		t.Fatalf("alerts = %d, want 2", n)
	}
	states, err := s.LoadRuleStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || !states[0].WasTrue || states[0].FireSeq != 2 {
		t.Fatalf("states = %+v", states)
	}
	rows, err := s.Read.Query(`SELECT fire_seq, detected_at FROM alerts ORDER BY alert_seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var seqs []int64
	var prev int64
	for rows.Next() {
		var seq, det int64
		if err := rows.Scan(&seq, &det); err != nil {
			t.Fatal(err)
		}
		if det <= prev {
			t.Fatalf("detected_at not increasing: %d after %d", det, prev)
		}
		prev = det
		seqs = append(seqs, seq)
	}
	if fmt.Sprint(seqs) != "[1 2]" {
		t.Fatalf("fire_seq = %v", seqs)
	}
	if prev < t0.Add(time.Minute).UnixNano() {
		t.Fatalf("detected_at %d is not the writer clock", prev)
	}
}

func TestNewsAlertFiresOncePerItem(t *testing.T) {
	s := openTest(t, WriterOptions{})
	ctx := context.Background()
	news := func(item string) WriteOp {
		return WriteOp{Alerts: []Alert{{RuleID: "rn", UserID: "u", Symbol: "AAPL", TriggeredAt: t0, NewsItemID: item}}}
	}
	for _, op := range []WriteOp{news("n1"), news("n2"), news("n1")} {
		if err := s.Writer.SubmitWait(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM alerts`); n != 2 {
		t.Fatalf("alerts = %d, want 2", n)
	}
	var seen []string
	if err := s.ScanNewsSeen(ctx, func(n NewsSeen) error { seen = append(seen, n.ItemID); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("seen = %v", seen)
	}
}

func TestDeleteRuleKeepsAlerts(t *testing.T) {
	s := openTest(t, WriterOptions{})
	ctx := context.Background()
	err := s.Writer.SubmitWait(ctx, WriteOp{
		Rules:       []RuleRow{{RuleID: "r1", UserID: "u", Name: "n", Kind: "stream", Symbols: []string{"A"}, Condition: json.RawMessage(`{}`), CreatedAt: t0}},
		Transitions: []StateTransition{{RuleID: "r1", Symbol: "A", WasTrue: true, At: t0}},
		Alerts:      []Alert{{RuleID: "r1", UserID: "u", Symbol: "A", TriggeredAt: t0}},
		NewsSeen:    []NewsSeen{{RuleID: "r1", Symbol: "A", ItemID: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Writer.SubmitWait(ctx, WriteOp{DeleteRules: []string{"r1"}}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM rules`:      0,
		`SELECT count(*) FROM rule_state`: 0,
		`SELECT count(*) FROM news_seen`:  0,
		`SELECT count(*) FROM alerts`:     1,
	} {
		if n := count(t, s, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

func TestCandleRingTrim(t *testing.T) {
	s := openTest(t, WriterOptions{})
	ctx := context.Background()
	candles := func(from, n int) []CandleRow {
		out := make([]CandleRow, n)
		for i := range out {
			out[i] = CandleRow{Symbol: "EVAL:A", Interval: "1min", Start: t0.Add(time.Duration(from+i) * time.Minute), Close: float64(from + i)}
		}
		return out
	}
	if err := s.Writer.SubmitWait(ctx, WriteOp{Candles: candles(0, 600)}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT count(*) FROM candles`); n != 500 {
		t.Fatalf("after warm-up: %d candles, want 500", n)
	}
	for i := range 49 {
		if err := s.Writer.SubmitWait(ctx, WriteOp{Candles: candles(600+i, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM candles`); n != 549 {
		t.Fatalf("before trim: %d candles, want 549", n)
	}
	if err := s.Writer.SubmitWait(ctx, WriteOp{Candles: candles(649, 1)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Candles(ctx, "EVAL:A", "1min", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 500 || got[0].Close != 150 || got[499].Close != 649 || !got[0].Start.Equal(t0.Add(150*time.Minute)) {
		t.Fatalf("ring = %d rows, first %+v, last %+v", len(got), got[0], got[len(got)-1])
	}
	last, err := s.Candles(ctx, "EVAL:A", "1min", 2)
	if err != nil || len(last) != 2 || last[1].Close != 649 {
		t.Fatalf("limit 2 = %+v, %v", last, err)
	}
}

func TestEvalStateAndCacheRoundTrip(t *testing.T) {
	s := openTest(t, WriterOptions{})
	ctx := context.Background()
	err := s.Writer.SubmitWait(ctx, WriteOp{
		EvalState: []EvalSymbolState{{Symbol: "EVAL:A", LastTickAt: t0, LastPrice: 1.5, OpenCandles: json.RawMessage(`{"1min":{}}`)}},
		Cache:     []CacheRow{{Endpoint: "statistics", Symbol: "AAPL", FetchedAt: t0, Body: []byte(`{"a":1}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, ok, err := s.EvalState(ctx, "EVAL:A")
	if err != nil || !ok || !e.LastTickAt.Equal(t0) || e.LastPrice != 1.5 || string(e.OpenCandles) != `{"1min":{}}` {
		t.Fatalf("eval state = %+v %v %v", e, ok, err)
	}
	if _, ok, _ := s.EvalState(ctx, "EVAL:B"); ok {
		t.Fatal("EVAL:B should be absent")
	}
	all, err := s.LoadEvalStates(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("all = %v %v", all, err)
	}
	c, ok, err := s.CacheGet(ctx, "statistics", "AAPL", "")
	if err != nil || !ok || string(c.Body) != `{"a":1}` || !c.FetchedAt.Equal(t0) {
		t.Fatalf("cache = %+v %v %v", c, ok, err)
	}
	n := 0
	if err := s.ScanCache(ctx, func(CacheRow) error { n++; return nil }); err != nil || n != 1 {
		t.Fatalf("scan = %d %v", n, err)
	}
}

func TestGroupCommit(t *testing.T) {
	s := openTest(t, WriterOptions{Linger: time.Second})
	var sizes []int
	var mu sync.Mutex
	s.Writer.commits = func(n int) { mu.Lock(); sizes = append(sizes, n); mu.Unlock() }
	ctx := context.Background()
	for i := range 3 {
		if err := s.Writer.Submit(ctx, WriteOp{Transitions: []StateTransition{{RuleID: fmt.Sprint(i), Symbol: "A", At: t0}}}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	if err := s.Writer.SubmitWait(ctx, WriteOp{}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("FlushNow waited for linger: %v", d)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(sizes) != "[4]" {
		t.Fatalf("commit sizes = %v, want [4]", sizes)
	}
	if n := count(t, s, `SELECT count(*) FROM rule_state`); n != 3 {
		t.Fatalf("rule_state = %d", n)
	}
}

func TestCapsSplitBatchesButNotOps(t *testing.T) {
	s := openTest(t, WriterOptions{Linger: time.Second, MaxOps: 2, MaxRows: 3})
	var sizes []int
	var mu sync.Mutex
	s.Writer.commits = func(n int) { mu.Lock(); sizes = append(sizes, n); mu.Unlock() }
	ctx := context.Background()
	big := WriteOp{}
	for i := range 5 { // larger than MaxRows: goes alone
		big.Transitions = append(big.Transitions, StateTransition{RuleID: "big", Symbol: fmt.Sprint(i), At: t0})
	}
	ops := []WriteOp{
		{Transitions: []StateTransition{{RuleID: "a", Symbol: "A", At: t0}}},
		{Transitions: []StateTransition{{RuleID: "b", Symbol: "A", At: t0}}},
		{Transitions: []StateTransition{{RuleID: "c", Symbol: "A", At: t0}}},
		big,
	}
	for _, op := range ops {
		if err := s.Writer.Submit(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Writer.SubmitWait(ctx, WriteOp{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(sizes) != "[2 1 1 1]" {
		t.Fatalf("commit sizes = %v, want [2 1 1 1]", sizes)
	}
	if n := count(t, s, `SELECT count(*) FROM rule_state`); n != 8 {
		t.Fatalf("rule_state = %d, want 8", n)
	}
}

func TestCommitFailureIsFatalAndAtomic(t *testing.T) {
	var fatal atomic.Int32
	s := openTest(t, WriterOptions{
		Linger:       time.Second,
		RetryBackoff: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		OnFatal:      func(error) { fatal.Add(1) },
	})
	ctx := context.Background()
	rule := RuleRow{RuleID: "dup", UserID: "u", Symbols: []string{"A"}, Condition: json.RawMessage(`{}`), CreatedAt: t0}
	if err := s.Writer.SubmitWait(ctx, WriteOp{Rules: []RuleRow{rule}}); err != nil {
		t.Fatal(err)
	}
	other := WriteOp{Alerts: []Alert{{RuleID: "x", UserID: "u", Symbol: "A", TriggeredAt: t0}}, Done: make(chan error, 1)}
	if err := s.Writer.Submit(ctx, other); err != nil {
		t.Fatal(err)
	}
	err := s.Writer.SubmitWait(ctx, WriteOp{Rules: []RuleRow{rule}}) // PK violation on every attempt
	if err == nil {
		t.Fatal("want error")
	}
	if err := <-other.Done; err == nil {
		t.Fatal("op in the failed batch must get the error")
	}
	for i := 0; fatal.Load() == 0 && i < 100; i++ { // Done is sent just before OnFatal
		time.Sleep(10 * time.Millisecond)
	}
	if fatal.Load() != 1 {
		t.Fatalf("OnFatal called %d times", fatal.Load())
	}
	if n := count(t, s, `SELECT count(*) FROM alerts`); n != 0 {
		t.Fatalf("failed batch committed %d alerts", n)
	}
}

func TestSubmitAfterClose(t *testing.T) {
	s := openTest(t, WriterOptions{})
	s.Writer.Close()
	if err := s.Writer.Submit(context.Background(), WriteOp{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
	if err := s.Writer.Submit(context.Background(), WriteOp{Done: make(chan error)}); err == nil {
		t.Fatal("unbuffered Done must be rejected")
	}
}
