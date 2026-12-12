package backtest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"hackathon-backend/app/condition"
	"hackathon-backend/app/marketdata"
)

// Limits of the days parameter.
const (
	DefaultDays = 30
	MaxDays     = 400
)

// Rule is what a backtest needs from a stored rule.
type Rule struct {
	Symbols []string
	Cond    condition.Condition
	Deps    condition.Deps
}

// RuleGetter loads a user's rule; it returns ErrRuleNotFound for a missing rule or one
// owned by another user. Implemented by an adapter over app/rule (consumer-side).
type RuleGetter interface {
	BacktestRule(ctx context.Context, userID, ruleID string) (Rule, error)
}

// RuleGetterFunc adapts a function to RuleGetter.
type RuleGetterFunc func(ctx context.Context, userID, ruleID string) (Rule, error)

// BacktestRule implements RuleGetter.
func (f RuleGetterFunc) BacktestRule(ctx context.Context, userID, ruleID string) (Rule, error) {
	return f(ctx, userID, ruleID)
}

// ErrRuleNotFound maps to 404.
var ErrRuleNotFound = errors.New("rule not found")

// UnavailableError means daily data could not be fetched right now (503, retry).
type UnavailableError struct{ Err error }

func (e *UnavailableError) Error() string { return e.Err.Error() + "; retry" }
func (e *UnavailableError) Unwrap() error { return e.Err }

// Service runs backtests.
type Service struct {
	rules    RuleGetter
	data     marketdata.Client
	now      func() time.Time
	log      *slog.Logger
	parallel int
}

// NewService builds a backtest service. now may be nil (time.Now), log may be nil.
func NewService(rules RuleGetter, data marketdata.Client, now func() time.Time, log *slog.Logger) *Service {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Service{rules: rules, data: data, now: now, log: log, parallel: 8}
}

// Run backtests a user's rule over the last days closed daily candles of each symbol.
// Errors: ErrRuleNotFound (404), *condition.ValidationError (400), *UnavailableError (503).
func (s *Service) Run(ctx context.Context, userID, ruleID string, days int) ([]Alert, error) {
	if days < 1 || days > MaxDays {
		return nil, &condition.ValidationError{Field: "days", Reason: fmt.Sprintf("must be an integer between 1 and %d, got %d", MaxDays, days)}
	}
	r, err := s.rules.BacktestRule(ctx, userID, ruleID)
	if err != nil {
		return nil, err
	}
	return s.RunRule(ctx, r, days)
}

// RunRule backtests an already loaded rule. Data is fetched on the Interactive lane.
func (s *Service) RunRule(ctx context.Context, r Rule, days int) ([]Alert, error) {
	if !r.Deps.Backtestable() {
		var ivs []string
		for _, iv := range r.Deps.Intervals {
			if iv != marketdata.Day1 {
				ivs = append(ivs, string(iv))
			}
		}
		return nil, &condition.ValidationError{Field: "rule_id", Reason: fmt.Sprintf(
			"backtest replays daily candles; this rule uses intraday interval %s, so it can only run on the stream", strings.Join(ivs, ", "))}
	}
	var need Need
	need.Add(r.Deps)
	needs := make(map[string]Need, len(r.Symbols))
	for _, sym := range r.Symbols {
		needs[sym] = need
	}
	data := LoadAll(ctx, s.data, marketdata.Interactive, needs, s.now(), s.parallel)

	alerts := []Alert{}
	order := map[string]int{}
	for i, sym := range r.Symbols {
		order[sym] = i
		sd := data[sym]
		if err := s.dataError(ctx, sd); err != nil {
			return nil, err
		}
		alerts = append(alerts, Walk(r.Cond, sd.Bars, len(sd.Bars)-days, sd.Fields, sym)...)
	}
	sort.SliceStable(alerts, func(i, j int) bool {
		if alerts[i].TriggeredAt != alerts[j].TriggeredAt {
			return alerts[i].TriggeredAt < alerts[j].TriggeredAt
		}
		return order[alerts[i].Symbol] < order[alerts[j].Symbol]
	})
	return alerts, nil
}

// dataError decides how a symbol's load failures surface. The API refusing a request
// (unknown symbol, bad indicator name or parameters, ambiguous output) is the rule's
// fault: 400 with the API's reason, so an agent can fix the rule. Anything else is
// transient: 503 — never a silent "no alerts".
func (s *Service) dataError(ctx context.Context, sd *SymbolData) error {
	errs := sd.Partial
	if sd.Err != nil {
		errs = append([]error{sd.Err}, errs...)
	}
	var transient error
	for _, err := range errs {
		var ve *condition.ValidationError
		var de *DataError
		switch {
		case errors.As(err, &ve):
			return &condition.ValidationError{Field: "condition", Reason: fmt.Sprintf("%s: %s", sd.Symbol, ve.Reason)}
		case errors.As(err, &de) && de.Rejected:
			return &condition.ValidationError{Field: "condition", Reason: fmt.Sprintf(
				"Twelve Data rejected %s; check the symbol, indicator name and parameters (https://twelvedata.com/docs#technical-indicators)", de.Error())}
		case transient == nil:
			transient = err
		}
	}
	if transient != nil {
		if ctx.Err() != nil {
			transient = fmt.Errorf("timed out fetching daily data for %s", sd.Symbol)
		}
		s.log.Warn("backtest data unavailable", "symbol", sd.Symbol, "err", transient)
		return &UnavailableError{Err: fmt.Errorf("daily data unavailable: %w", transient)}
	}
	return nil
}
