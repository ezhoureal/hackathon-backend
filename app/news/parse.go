// Package news polls Twelve Data /press_releases on the Background lane and emits
// one-shot event alerts per (rule_id, symbol, item_id) (ruling L5).
package news

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Item is a single parsed press release from Twelve Data /press_releases.
type Item struct {
	ID          string
	Title       string
	URL         string
	Source      string
	PublishedAt time.Time
}

type pressReleasesResponse struct {
	Status        string             `json:"status"`
	Code          int                `json:"code"`
	Message       string             `json:"message"`
	PressReleases []pressReleaseItem `json:"press_releases"`
}

type pressReleaseItem struct {
	ID          string `json:"id"`
	PublishedAt string `json:"published_at"`
	Datetime    string `json:"datetime"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Source      string `json:"source"`
}

// parsePressReleases decodes a Twelve Data /press_releases JSON payload.
func parsePressReleases(symbol string, raw json.RawMessage) ([]Item, error) {
	var resp pressReleasesResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode press_releases for %s: %w", symbol, err)
	}
	if resp.Status == "error" {
		if resp.Code == 400 || resp.Code == 404 {
			return nil, nil
		}
		return nil, fmt.Errorf("press_releases error for %s (code %d): %s", symbol, resp.Code, resp.Message)
	}

	items := make([]Item, 0, len(resp.PressReleases))
	for _, pr := range resp.PressReleases {
		tsRaw := strings.TrimSpace(pr.PublishedAt)
		if tsRaw == "" {
			tsRaw = strings.TrimSpace(pr.Datetime)
		}
		pubAt, ok := parseTimestamp(tsRaw)
		if !ok {
			continue
		}
		id := strings.TrimSpace(pr.ID)
		if id == "" {
			id = fallbackItemID(symbol, tsRaw, pr.Title, pr.URL)
		}
		items = append(items, Item{
			ID:          id,
			Title:       pr.Title,
			URL:         pr.URL,
			Source:      pr.Source,
			PublishedAt: pubAt,
		})
	}
	return items, nil
}

func parseTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func fallbackItemID(symbol, tsRaw, title, url string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", symbol, tsRaw, title, url)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func itemValues(it Item) json.RawMessage {
	b, err := json.Marshal(struct {
		ItemID string `json:"item_id"`
		Title  string `json:"title,omitempty"`
		URL    string `json:"url,omitempty"`
		Source string `json:"source,omitempty"`
	}{
		ItemID: it.ID,
		Title:  it.Title,
		URL:    it.URL,
		Source: it.Source,
	})
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}
