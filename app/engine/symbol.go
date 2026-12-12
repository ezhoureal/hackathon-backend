package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hackathon-backend/app/condition"
	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
	"hackathon-backend/app/rule"
)

// ruleEntry is one active stream rule.
type ruleEntry struct {
	id, userID string
	symbols    []string
	cond       condition.Condition
	deps       condition.Deps
	bindings   []*binding
}

// binding is one (rule, symbol) pair with its edge state (D3/D4).
type binding struct {
	rule    *ruleEntry
	sym     *symState
	wasTrue bool
	stamp   uint64 // == Engine.seq when already evaluated in the current step
	removed bool
}

// symState is everything the engine holds for one symbol.
type symState struct {
	name     string
	eval     bool
	lastTick time.Time
	// lastUsed is the wall-clock time of the last tick request or binding change (eviction).
	lastUsed time.Time
	// lastMinute is the newest feed minute seen (live only); an older one is a correction.
	lastMinute time.Time
	// prev/cur are the snapshots before and after the latest step (D5). Each step rolls exactly
	// what it changed into prev, so crosses compare the state before a step with the state after.
	prev, cur condition.Snapshot
	series    map[marketdata.Interval]*series
	onPrice   []*binding
	onClose   map[marketdata.Interval][]*binding
	fresh     []*binding // added since the last tick: evaluated on the next tick whatever they depend on
	nBind     int
}

// series is one (symbol, interval): the open candle, the closed-candle history and the
// indicator bank fed on every close.
type series struct {
	iv            marketdata.Interval
	d             time.Duration
	open          *marketdata.Candle
	openLast      time.Time // time of the last tick folded into open (warm-up merge)
	closedThrough time.Time // start of the newest closed bucket
	hist          []marketdata.Candle
	bank          *indicator.Bank
	specs         map[string]*specRef // by Spec.Key()
	warm          bool                // values are exposed in cur only when warm (D4)
	gen           uint64              // guards stale warm-up results
	attempts      int                 // failed warm-ups in a row
	// before holds prev's indicator values from just before the last close rolled them,
	// i.e. the bar before the newest closed one. A correction of the newest bar restores
	// them into prev, so crosses_* compares bar N-1 with corrected bar N, not N with N.
	before map[string]float64
}

type specRef struct {
	spec indicator.Spec
	refs int
}

type bindKey struct{ rule, symbol string }

func isEval(sym string) bool { return strings.HasPrefix(sym, EvalPrefix) }

// newRuleEntry parses a rule; nil, nil means it is not a stream rule (daily rules run in app/daily).
func newRuleEntry(r rule.Rule) (*ruleEntry, error) {
	cond, deps, err := condition.Parse(r.Condition)
	if err != nil {
		return nil, err
	}
	if deps.Daily() || deps.News() {
		return nil, nil
	}
	for _, s := range deps.Indicators {
		if !s.Local() || s.Interval.Duration() <= 0 {
			return nil, fmt.Errorf("indicator %s cannot run on the stream", s.Key())
		}
	}
	syms := slices.Compact(slices.Sorted(slices.Values(r.Symbols)))
	return &ruleEntry{id: r.ID, userID: r.UserID, symbols: syms, cond: cond, deps: deps}, nil
}

// symbol returns the in-memory state of name, creating it. EVAL symbols must go through
// evalSymbol first so persisted state is restored rather than replaced.
func (e *Engine) symbol(name string) *symState {
	if s := e.symbols[name]; s != nil {
		return s
	}
	return e.newSymbol(name)
}

// newSymbol registers a fresh state. EVAL symbols get every stream interval at once so a rule
// added later sees candles from all ticks already sent.
func (e *Engine) newSymbol(name string) *symState {
	s := &symState{
		name:     name,
		eval:     isEval(name),
		lastUsed: e.now(),
		prev:     condition.Snapshot{Indicators: map[string]float64{}},
		cur:      condition.Snapshot{Indicators: map[string]float64{}},
		series:   map[marketdata.Interval]*series{},
		onClose:  map[marketdata.Interval][]*binding{},
	}
	e.symbols[name] = s
	if s.eval {
		e.nEval++
		for _, iv := range streamIntervals {
			e.seriesFor(s, iv, true)
		}
	}
	return s
}

// dropSymbol forgets s. For an EVAL symbol everything is already on disk (applyEval commits
// before replying), so evalSymbol can bring it back exactly.
func (e *Engine) dropSymbol(s *symState) {
	delete(e.symbols, s.name)
	if s.eval {
		e.nEval--
	}
}

// evictIdle drops EVAL symbols no rule uses and no tick touched for EvalIdle (D: memory holds
// only what a rule or a recent request needs; the rest lives in SQLite). Live symbols need no
// sweep: removeRule drops them with their last binding.
func (e *Engine) evictIdle(now time.Time) {
	for _, s := range e.symbols {
		if s.eval && s.nBind == 0 && now.Sub(s.lastUsed) >= EvalIdle {
			e.dropSymbol(s)
		}
	}
}

// makeRoom evicts unbound EVAL symbols, least recently used first, until n more fit under
// MaxEvalSymbols. keep protects the symbols of the request being served.
func (e *Engine) makeRoom(n int, keep func(string) bool) {
	over := e.nEval + n - MaxEvalSymbols
	if over <= 0 {
		return
	}
	var idle []*symState
	for _, s := range e.symbols {
		if s.eval && s.nBind == 0 && !keep(s.name) {
			idle = append(idle, s)
		}
	}
	slices.SortFunc(idle, func(a, b *symState) int { return a.lastUsed.Compare(b.lastUsed) })
	for _, s := range idle[:min(over, len(idle))] {
		e.dropSymbol(s)
	}
}

// seriesFor returns s's series for iv, creating it. A new live series starts cold and, outside
// boot, starts its warm-up.
func (e *Engine) seriesFor(s *symState, iv marketdata.Interval, boot bool) *series {
	if ser := s.series[iv]; ser != nil {
		return ser
	}
	ser := &series{iv: iv, d: iv.Duration(), bank: indicator.NewBank(), specs: map[string]*specRef{}, warm: s.eval}
	s.series[iv] = ser
	if !s.eval && !boot {
		e.startWarmup(s, ser)
	}
	return ser
}

// out is the map the bank writes into: the snapshot when warm, nowhere when cold.
func (s *symState) out(ser *series) map[string]float64 {
	if ser.warm {
		return s.cur.Indicators
	}
	return nil
}

func (e *Engine) acquireSpec(s *symState, ser *series, spec indicator.Spec) {
	k := spec.Key()
	if r := ser.specs[k]; r != nil {
		r.refs++
		return
	}
	ser.specs[k] = &specRef{spec: spec, refs: 1}
	if err := ser.bank.Acquire(spec, s.out(ser)); err != nil {
		e.log.Error("acquire indicator", "symbol", s.name, "spec", k, "err", err)
		return
	}
	// The first close after this compares against the value as of now, not against Unknown.
	if v, ok := s.cur.Indicators[k]; ok {
		s.prev.Indicators[k] = v
	}
}

func releaseSpec(s *symState, ser *series, spec indicator.Spec) {
	k := spec.Key()
	r := ser.specs[k]
	if r == nil {
		return
	}
	if r.refs--; r.refs > 0 {
		return
	}
	delete(ser.specs, k)
	ser.bank.Release(spec, s.cur.Indicators)
	delete(s.cur.Indicators, k)
	delete(s.prev.Indicators, k)
}

// addRule registers r's bindings. state holds was_true at boot (nil for a new rule). At boot no
// WebSocket symbol is acquired and no warm-up starts; start() does both once everything is loaded.
func (e *Engine) addRule(r *ruleEntry, state map[bindKey]bool, boot bool) error {
	if _, ok := e.rules[r.id]; ok {
		return nil
	}
	var acquired []string
	undo := func() {
		for _, sym := range acquired {
			e.d.Stream.Release(sym)
		}
	}
	newEval := 0
	for _, sym := range r.symbols {
		if isEval(sym) {
			s, err := e.evalSymbol(sym)
			if err != nil {
				undo()
				return err
			}
			if s == nil {
				newEval++
			}
			continue
		}
		if e.symbols[sym] != nil {
			continue
		}
		if boot || e.d.Stream == nil {
			continue
		}
		if err := e.d.Stream.Acquire(sym); err != nil {
			undo()
			if errors.Is(err, marketdata.ErrCapacity) {
				return rule.Reject(fmt.Sprintf("symbols: %q cannot be streamed: the websocket symbol limit is reached; remove rules on other symbols first", sym))
			}
			return fmt.Errorf("subscribe %s: %w", sym, err)
		}
		acquired = append(acquired, sym)
	}
	e.makeRoom(newEval, func(name string) bool { return slices.Contains(r.symbols, name) })
	if e.nEval+newEval > MaxEvalSymbols {
		undo()
		return rule.Reject(fmt.Sprintf("symbols: at most %d EVAL: symbols can have rules at once; delete rules on other EVAL: symbols first", MaxEvalSymbols))
	}

	for _, sym := range r.symbols {
		s := e.symbol(sym)
		b := &binding{rule: r, sym: s, wasTrue: state[bindKey{r.id, sym}]}
		for _, spec := range r.deps.Indicators {
			e.acquireSpec(s, e.seriesFor(s, spec.Interval, boot), spec)
		}
		// Price rules change on every tick; crossing rules must be re-judged on the tick after
		// a crossing (it is over by then), or another branch turning true later is lost.
		if r.deps.Price || r.deps.Cross || len(r.deps.Indicators) == 0 {
			s.onPrice = append(s.onPrice, b)
		}
		for _, iv := range r.deps.Intervals {
			s.onClose[iv] = append(s.onClose[iv], b)
		}
		s.fresh = append(s.fresh, b)
		s.nBind++
		r.bindings = append(r.bindings, b)
	}
	e.rules[r.id] = r
	return nil
}

func (e *Engine) removeRule(id string) {
	r := e.rules[id]
	if r == nil {
		return
	}
	delete(e.rules, id)
	for _, b := range r.bindings {
		b.removed = true
		s := b.sym
		s.onPrice = without(s.onPrice, b)
		for _, iv := range r.deps.Intervals {
			if s.onClose[iv] = without(s.onClose[iv], b); len(s.onClose[iv]) == 0 {
				delete(s.onClose, iv)
			}
		}
		for _, spec := range r.deps.Indicators {
			ser := s.series[spec.Interval]
			if ser == nil {
				continue
			}
			releaseSpec(s, ser, spec)
			if len(ser.specs) == 0 && !s.eval {
				ser.gen++ // an in-flight warm-up is ignored
				delete(s.series, spec.Interval)
			}
		}
		if s.nBind--; s.nBind == 0 {
			if s.eval {
				s.lastUsed = e.now() // evictable after EvalIdle
			} else {
				if e.d.Stream != nil {
					e.d.Stream.Release(s.name)
				}
				e.dropSymbol(s)
			}
		}
	}
}

func without(bs []*binding, b *binding) []*binding {
	for i, x := range bs {
		if x == b {
			last := len(bs) - 1
			bs[i] = bs[last]
			bs[last] = nil
			return bs[:last]
		}
	}
	return bs
}
