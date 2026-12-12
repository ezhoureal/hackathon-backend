package marketdata

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/url"
	"strings"
	"time"
)

// CacheEntry is one persisted REST response (a row of 01's api_cache table).
type CacheEntry struct {
	Endpoint  string // "time_series", "statistics", "ind:rsi", ...
	Symbol    string
	Params    string // canonical query, "" if none
	FetchedAt time.Time
	Body      []byte // raw response body
}

// CacheStore persists cache entries. The lead adapts it to store.Writer (WriteOp.Cache).
// SaveCache is called from fetch goroutines, never from the engine loop.
type CacheStore interface {
	SaveCache(ctx context.Context, e CacheEntry) error
}

var dailyParams = url.Values{"interval": {string(Day1)}, "outputsize": {"500"}}.Encode()

const (
	lagRetry  = 15 * time.Minute // a fetch without the expected bar is fresh this long
	lagGiveUp = 6 * time.Hour    // after this, a missing bar means "no session" (holiday)
)

// dailyEntry is the cached daily series of one symbol.
type dailyEntry struct {
	candles   []Candle
	class     AssetClass
	newest    string // date of the newest bar, in the exchange timezone
	fetchedAt time.Time
}

// fresh: fetched after the latest daily close point, and either the bar of that close is in it
// or we retried recently, or the close point is long past (no session that day).
func dailyFresh(class AssetClass, newest string, fetchedAt, now time.Time) bool {
	cp := LastDailyClose(class, now)
	if fetchedAt.Before(cp) {
		return false
	}
	if newest >= expectedDate(class, cp) {
		return true
	}
	return now.Before(fetchedAt.Add(lagRetry)) || !fetchedAt.Before(cp.Add(lagGiveUp))
}

func (e *dailyEntry) fresh(now time.Time) bool {
	return dailyFresh(e.class, e.newest, e.fetchedAt, now)
}

// lagging reports whether the entry lacks the bar of the latest close point.
func (e *dailyEntry) lagging(now time.Time) bool {
	return e.newest < expectedDate(e.class, LastDailyClose(e.class, now))
}

func (s *Service) putDaily(symbol string, body []byte, fetched time.Time) (*dailyEntry, error) {
	b, err := decodeSeries(body)
	if err != nil {
		return nil, err
	}
	if apiErr := parseAPIError(200, body); apiErr != nil {
		return nil, apiErr
	}
	cs, err := b.candles(Day1)
	if err != nil {
		return nil, err
	}
	e := &dailyEntry{candles: cs, class: AssetClassOf(symbol), fetchedAt: fetched}
	if len(cs) > 0 {
		e.newest = cs[len(cs)-1].Start.Format(time.DateOnly)
	}
	s.mu.Lock()
	s.daily[symbol] = e
	s.mu.Unlock()
	return e, nil
}

// docEntry is one cached fundamentals response.
type docEntry struct {
	raw       json.RawMessage
	doc       any // decoded with UseNumber, for Field
	noData    bool
	reason    string // the API's message when noData
	fetchedAt time.Time
}

// fundamentalsTTL is 18 h + hash(symbol) mod 6 h: ≤ 24 h, and refreshes of many symbols spread.
func fundamentalsTTL(symbol string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(symbol))
	return 18*time.Hour + time.Duration(h.Sum32()%uint32(6*3600))*time.Second
}

func (e *docEntry) fresh(now time.Time, symbol string) bool {
	return now.Before(e.fetchedAt.Add(fundamentalsTTL(symbol)))
}

func (s *Service) putDoc(endpoint, symbol string, body []byte, fetched time.Time) (*docEntry, error) {
	e := &docEntry{raw: body, fetchedAt: fetched}
	if apiErr := parseAPIError(200, body); apiErr != nil {
		if !apiErr.noData() {
			return nil, apiErr
		}
		e.noData = true
		e.reason = apiErr.Message
	} else {
		doc, err := decodeDoc(body)
		if err != nil {
			return nil, fmt.Errorf("decode %s for %s: %w", endpoint, symbol, err)
		}
		e.doc = doc
	}
	s.mu.Lock()
	s.docs[endpoint+"|"+symbol] = e
	s.mu.Unlock()
	return e, nil
}

// indEntry is one cached indicator response.
type indEntry struct {
	points    []IndicatorPoint
	iv        Interval
	class     AssetClass
	newest    string
	fetchedAt time.Time
}

func (e *indEntry) fresh(now time.Time) bool {
	if e.iv == Day1 {
		return dailyFresh(e.class, e.newest, e.fetchedAt, now)
	}
	d := e.iv.Duration()
	if d == 0 {
		return false
	}
	return now.Before(e.fetchedAt.Truncate(d).Add(d))
}

func (s *Service) putIndicator(name, symbol string, pq url.Values, body []byte, fetched time.Time) (*indEntry, error) {
	if apiErr := parseAPIError(200, body); apiErr != nil {
		return nil, apiErr
	}
	b, err := decodeSeries(body)
	if err != nil {
		return nil, err
	}
	iv := Interval(pq.Get("interval"))
	pts, err := b.points(iv)
	if err != nil {
		return nil, err
	}
	e := &indEntry{points: pts, iv: iv, class: AssetClassOf(symbol), fetchedAt: fetched}
	if len(pts) > 0 {
		e.newest = pts[len(pts)-1].Start.Format(time.DateOnly)
	}
	s.mu.Lock()
	s.inds[indKey(name, symbol, pq)] = e
	s.mu.Unlock()
	return e, nil
}

// LoadCache restores one persisted entry at boot (call it for every api_cache row before Run
// serves traffic). Unknown or broken rows return an error; the caller logs and continues.
func (s *Service) LoadCache(e CacheEntry) error {
	var err error
	switch {
	case e.Endpoint == "time_series":
		if e.Params != dailyParams {
			return fmt.Errorf("api_cache time_series %s: unexpected params %q", e.Symbol, e.Params)
		}
		_, err = s.putDaily(e.Symbol, e.Body, e.FetchedAt)
	case strings.HasPrefix(e.Endpoint, "ind:"):
		var pq url.Values
		pq, err = url.ParseQuery(e.Params)
		if err == nil {
			_, err = s.putIndicator(strings.TrimPrefix(e.Endpoint, "ind:"), e.Symbol, pq, e.Body, e.FetchedAt)
		}
	case UncachedEndpoints[e.Endpoint]:
		return nil
	default:
		_, err = s.putDoc(e.Endpoint, e.Symbol, e.Body, e.FetchedAt)
	}
	if err != nil {
		return fmt.Errorf("api_cache %s %s: %w", e.Endpoint, e.Symbol, err)
	}
	return nil
}
