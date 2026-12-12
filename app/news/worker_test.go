package news

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hackathon-backend/app/marketdata/marketdatatest"
	"hackathon-backend/app/rule"
	"hackathon-backend/internal/store"
)

type fakeWriter struct {
	ops []store.WriteOp
	err error
}

func (f *fakeWriter) Submit(_ context.Context, op store.WriteOp) error {
	if f.err != nil {
		if op.Done != nil {
			op.Done <- f.err
		}
		return nil
	}
	f.ops = append(f.ops, op)
	if op.Done != nil {
		op.Done <- nil
	}
	return nil
}

func (f *fakeWriter) totalAlerts() int {
	n := 0
	for _, op := range f.ops {
		n += len(op.Alerts)
	}
	return n
}

func TestParsePressReleases(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantCount int
		wantID    string
		wantErr   bool
	}{
		{
			name:      "explicit_id_and_rfc3339",
			raw:       `{"status":"ok","press_releases":[{"id":"pr1","published_at":"2026-12-12T10:00:00Z","title":"T1","url":"https://x","source":"BW"}]}`,
			wantCount: 1,
			wantID:    "pr1",
		},
		{
			name:      "missing_id_uses_deterministic_hash_and_datetime",
			raw:       `{"status":"ok","press_releases":[{"datetime":"2026-12-12 10:00:00","title":"T2","url":"https://y"}]}`,
			wantCount: 1,
			wantID:    fallbackItemID("AAPL", "2026-12-12 10:00:00", "T2", "https://y"),
		},
		{
			name:      "api_404_error_returns_empty",
			raw:       `{"status":"error","code":404,"message":"not found"}`,
			wantCount: 0,
		},
		{
			name:    "api_500_error_returns_err",
			raw:     `{"status":"error","code":500,"message":"boom"}`,
			wantErr: true,
		},
		{
			name:    "invalid_json",
			raw:     `{bad`,
			wantErr: true,
		},
		{
			name:      "skips_item_with_unparseable_timestamp",
			raw:       `{"status":"ok","press_releases":[{"id":"bad","datetime":"not-a-date","title":"X"}]}`,
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			items, err := parsePressReleases("AAPL", json.RawMessage(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(items) != tc.wantCount {
				t.Fatalf("len(items) = %d, want %d", len(items), tc.wantCount)
			}
			if tc.wantCount > 0 && items[0].ID != tc.wantID {
				t.Fatalf("ID = %q, want %q", items[0].ID, tc.wantID)
			}
		})
	}
}

func TestFirstPollFiltersHistoricalItemsAndClampsFuture(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	created := now.Add(-1 * time.Hour)

	client := marketdatatest.NewClient()
	client.Endpoints["press_releases|AAPL"] = json.RawMessage(`{
		"status": "ok",
		"press_releases": [
			{"id": "old", "published_at": "2026-12-12T10:00:00Z", "title": "Old"},
			{"id": "new", "published_at": "2026-12-12T11:30:00Z", "title": "New"},
			{"id": "future", "published_at": "2026-12-12T12:05:00Z", "title": "Future"}
		]
	}`)

	fw := &fakeWriter{}
	w := New(client, nil, fw, func() time.Time { return now })
	if err := w.AddRule(ctx, rule.Rule{
		ID:        "r1",
		UserID:    "u1",
		Kind:      "news",
		Symbols:   []string{"AAPL"},
		CreatedAt: created,
	}); err != nil {
		t.Fatalf("AddRule: %v", err)
	}

	if err := w.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	if fw.totalAlerts() != 2 {
		t.Fatalf("alerts = %d, want 2", fw.totalAlerts())
	}
	for _, a := range fw.ops[0].Alerts {
		if a.NewsItemID == "old" {
			t.Fatalf("historical item should not fire")
		}
		if a.NewsItemID == "future" && !a.TriggeredAt.Equal(now) {
			t.Fatalf("future TriggeredAt = %v, want clamped %v", a.TriggeredAt, now)
		}
	}
}

func TestFanoutAndDedup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	client := marketdatatest.NewClient()
	client.Endpoints["press_releases|AAPL"] = json.RawMessage(`{
		"status": "ok",
		"press_releases": [
			{"id": "pr1", "published_at": "2026-12-12T11:50:00Z", "title": "Launch"}
		]
	}`)

	fw := &fakeWriter{}
	w := New(client, nil, fw, func() time.Time { return now })
	for _, id := range []string{"r1", "r2"} {
		if err := w.AddRule(ctx, rule.Rule{
			ID:        id,
			UserID:    "u1",
			Kind:      "news",
			Symbols:   []string{"AAPL"},
			CreatedAt: now.Add(-1 * time.Hour),
		}); err != nil {
			t.Fatalf("AddRule %s: %v", id, err)
		}
	}

	if err := w.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("PollOnce 1: %v", err)
	}
	if client.Calls["press_releases"] != 1 {
		t.Fatalf("REST calls = %d, want 1", client.Calls["press_releases"])
	}
	if fw.totalAlerts() != 2 {
		t.Fatalf("alerts = %d, want 2", fw.totalAlerts())
	}

	if err := w.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("PollOnce 2: %v", err)
	}
	if fw.totalAlerts() != 2 {
		t.Fatalf("expected no duplicate alerts on second poll, got %d", fw.totalAlerts())
	}
}

func TestRestartPersistenceAndSameTimestampItems(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	dbPath := filepath.Join(t.TempDir(), "news.db")

	st, err := store.Open(ctx, dbPath, store.WriterOptions{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	r := rule.Rule{
		ID:        "r1",
		UserID:    "u1",
		Name:      "AAPL news",
		Kind:      "news",
		Symbols:   []string{"AAPL"},
		Condition: json.RawMessage(`{"news":{}}`),
		CreatedAt: now.Add(-1 * time.Hour),
	}
	if err := st.Writer.SubmitWait(ctx, store.WriteOp{
		Rules: []store.RuleRow{{
			RuleID:    r.ID,
			UserID:    r.UserID,
			Name:      r.Name,
			Kind:      r.Kind,
			Symbols:   r.Symbols,
			Condition: r.Condition,
			CreatedAt: r.CreatedAt,
		}},
	}); err != nil {
		t.Fatalf("insert rule: %v", err)
	}

	client := marketdatatest.NewClient()
	// Two distinct items sharing the exact same published_at (tests L4 fire_seq).
	client.Endpoints["press_releases|AAPL"] = json.RawMessage(`{
		"status": "ok",
		"press_releases": [
			{"id": "pr1", "published_at": "2026-12-12T11:50:00Z", "title": "First"},
			{"id": "pr2", "published_at": "2026-12-12T11:50:00Z", "title": "Second"}
		]
	}`)

	w1 := New(client, st, st.Writer, func() time.Time { return now })
	if err := w1.Load(ctx, []rule.Rule{r}); err != nil {
		t.Fatalf("w1.Load: %v", err)
	}
	if err := w1.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("w1.PollOnce: %v", err)
	}

	countAlerts := func() int {
		var n int
		if err := st.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM alerts WHERE rule_id = 'r1'`).Scan(&n); err != nil {
			t.Fatalf("count alerts: %v", err)
		}
		return n
	}
	if n := countAlerts(); n != 2 {
		t.Fatalf("alerts after w1 = %d, want 2", n)
	}

	// Simulate restart: fresh Worker loaded from the same store.
	w2 := New(client, st, st.Writer, func() time.Time { return now })
	if err := w2.Load(ctx, []rule.Rule{r}); err != nil {
		t.Fatalf("w2.Load: %v", err)
	}
	if err := w2.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("w2.PollOnce same items: %v", err)
	}
	if n := countAlerts(); n != 2 {
		t.Fatalf("alerts after restart with same items = %d, want 2", n)
	}

	// Add a new item after restart.
	client.Endpoints["press_releases|AAPL"] = json.RawMessage(`{
		"status": "ok",
		"press_releases": [
			{"id": "pr1", "published_at": "2026-12-12T11:50:00Z", "title": "First"},
			{"id": "pr2", "published_at": "2026-12-12T11:50:00Z", "title": "Second"},
			{"id": "pr3", "published_at": "2026-12-12T11:55:00Z", "title": "Third"}
		]
	}`)
	if err := w2.PollOnce(ctx, "AAPL"); err != nil {
		t.Fatalf("w2.PollOnce new item: %v", err)
	}
	if n := countAlerts(); n != 3 {
		t.Fatalf("alerts after new item = %d, want 3", n)
	}
}

func TestRemoveRuleAndErrors(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	client := marketdatatest.NewClient()
	fw := &fakeWriter{}
	w := New(client, nil, fw, func() time.Time { return now })

	if err := w.AddRule(ctx, rule.Rule{
		ID:        "r1",
		UserID:    "u1",
		Kind:      "news",
		Symbols:   []string{"SPY"},
		CreatedAt: now.Add(-1 * time.Hour),
	}); err != nil {
		t.Fatalf("AddRule: %v", err)
	}

	// ErrNoData (e.g. ETF with no press releases) is non-fatal.
	if err := w.PollOnce(ctx, "SPY"); err != nil {
		t.Fatalf("expected nil on ErrNoData, got %v", err)
	}

	// Transient error does not poison seen set; subsequent poll succeeds.
	client.Endpoints["press_releases|SPY"] = json.RawMessage(`{
		"status":"ok",
		"press_releases":[{"id":"p1","published_at":"2026-12-12T11:50:00Z","title":"News"}]
	}`)
	client.Err = errors.New("429 rate limit")
	if err := w.PollOnce(ctx, "SPY"); err == nil {
		t.Fatalf("expected error on transient failure")
	}
	client.Err = nil
	if err := w.PollOnce(ctx, "SPY"); err != nil {
		t.Fatalf("PollOnce retry: %v", err)
	}
	if fw.totalAlerts() != 1 {
		t.Fatalf("alerts = %d, want 1", fw.totalAlerts())
	}

	// RemoveRule stops further polling and prunes seen.
	if err := w.RemoveRule(ctx, "r1"); err != nil {
		t.Fatalf("RemoveRule: %v", err)
	}
	if len(w.seen) != 0 {
		t.Fatalf("expected seen map pruned, got %d", len(w.seen))
	}
	callsBefore := client.Calls["press_releases"]
	if err := w.PollOnce(ctx, "SPY"); err != nil {
		t.Fatalf("PollOnce after remove: %v", err)
	}
	if client.Calls["press_releases"] != callsBefore {
		t.Fatalf("expected no REST call after last rule removed")
	}
}

func TestAdaptivePacing(t *testing.T) {
	tests := []struct {
		n            int
		wantInterval time.Duration
	}{
		{0, 60 * time.Second},
		{1, 60 * time.Second},
		{120, 60 * time.Second},
		{240, 2 * time.Minute},
		{600, 5 * time.Minute},
		{1500, 12*time.Minute + 30*time.Second},
	}
	for _, tc := range tests {
		if got := AdaptiveInterval(tc.n); got != tc.wantInterval {
			t.Errorf("AdaptiveInterval(%d) = %v, want %v", tc.n, got, tc.wantInterval)
		}
		if d := PaceDelay(tc.n); d < minPaceDelay {
			t.Errorf("PaceDelay(%d) = %v, below floor %v", tc.n, d, minPaceDelay)
		}
	}
}
