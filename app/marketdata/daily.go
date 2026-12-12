package marketdata

import (
	"context"
	"errors"
	"sync"
)

const refreshWorkers = 64

// RefreshResult reports a RefreshDaily run.
type RefreshResult struct {
	Fresh   []string         // daily series contains the bar of the latest close point
	Lagging []string         // fetched, but that bar is not published yet (or no session): rerun later
	Failed  map[string]error // daily series could not be fetched
}

// RefreshDaily brings the daily series and the given fundamentals endpoints of every symbol up
// to date on the Background lane, and returns when all are done or ctx ends. Up-to-date entries
// cost nothing, so app/daily can call it at each asset class's close point (NextDailyClose) and
// again later for Lagging symbols. Endpoint failures are logged and surface as Unknown fields.
func (s *Service) RefreshDaily(ctx context.Context, symbols, endpoints []string) RefreshResult {
	res := RefreshResult{Failed: map[string]error{}}
	var mu sync.Mutex
	jobs := make(chan string)
	var wg sync.WaitGroup
	for range min(refreshWorkers, len(symbols)) {
		wg.Go(func() {
			for sym := range jobs {
				_, err := s.dailySeries(ctx, Background, sym)
				for _, ep := range endpoints {
					if _, eerr := s.Endpoint(ctx, Background, ep, sym); eerr != nil && !errors.Is(eerr, ErrNoData) && ctx.Err() == nil {
						s.log.Warn("daily refresh: endpoint failed", "endpoint", ep, "symbol", sym, "err", eerr)
					}
				}
				mu.Lock()
				switch {
				case err != nil:
					res.Failed[sym] = err
				case s.dailyLagging(sym):
					res.Lagging = append(res.Lagging, sym)
				default:
					res.Fresh = append(res.Fresh, sym)
				}
				mu.Unlock()
			}
		})
	}
	for _, sym := range symbols {
		select {
		case jobs <- sym:
		case <-ctx.Done():
			mu.Lock()
			res.Failed[sym] = ctx.Err()
			mu.Unlock()
		}
	}
	close(jobs)
	wg.Wait()
	return res
}

func (s *Service) dailyLagging(symbol string) bool {
	s.mu.RLock()
	e := s.daily[symbol]
	s.mu.RUnlock()
	return e == nil || e.lagging(s.clock.Now())
}
