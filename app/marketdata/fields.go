package marketdata

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	fieldFetchTimeout = 2 * time.Minute
	fieldCooldown     = time.Minute
)

// Field implements condition.FieldSource from the in-memory fundamentals cache. It never blocks:
// a missing or expired document starts one Background fetch.
//
//	ok=false, ready=true   the API has no such data or the path is absent → the comparison is False
//	ready=false            not loaded yet or the fetch failed → Unknown
//
// An expired document is still served (stale beats Unknown) while it refreshes.
func (s *Service) Field(symbol, path string) (v float64, ok bool, ready bool) {
	endpoint, inner, _ := strings.Cut(path, ".")
	key := endpoint + "|" + symbol
	s.mu.RLock()
	e := s.docs[key]
	s.mu.RUnlock()
	if e == nil {
		s.prefetch(endpoint, symbol)
		return 0, false, false
	}
	if !e.fresh(s.clock.Now(), symbol) {
		s.prefetch(endpoint, symbol)
	}
	if e.noData || inner == "" {
		return 0, false, true
	}
	if s.lookup == nil {
		return 0, false, false
	}
	if v, ok = s.lookup(e.doc, inner); ok {
		return v, true, true
	}
	// Twelve Data wraps some responses in a key named like the endpoint: /statistics is
	// {"meta":…,"statistics":{"valuations_metrics":…}} while the spec writes
	// "statistics.valuations_metrics.trailing_pe". /earnings is {"earnings":[…]} and the spec writes
	// "earnings.earnings.0.…", which the direct walk above already resolves.
	if m, isObj := e.doc.(map[string]any); isObj {
		if inside, has := m[endpoint]; has {
			v, ok = s.lookup(inside, inner)
		}
	}
	return v, ok, true
}

func (s *Service) prefetch(endpoint, symbol string) {
	if endpoint == "" || UncachedEndpoints[endpoint] {
		return
	}
	key := endpoint + "|" + symbol
	now := s.clock.Now()
	s.mu.Lock()
	if s.prefetching[key] || now.Before(s.cooldown[key]) {
		s.mu.Unlock()
		return
	}
	s.prefetching[key] = true
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fieldFetchTimeout)
		defer cancel()
		_, err := s.Endpoint(ctx, Background, endpoint, symbol)
		s.mu.Lock()
		delete(s.prefetching, key)
		if err != nil && !errors.Is(err, ErrNoData) {
			s.cooldown[key] = s.clock.Now().Add(fieldCooldown)
		}
		s.mu.Unlock()
		if err != nil && !errors.Is(err, ErrNoData) {
			s.log.Warn("field prefetch failed", "endpoint", endpoint, "symbol", symbol, "err", err)
		}
	}()
}
