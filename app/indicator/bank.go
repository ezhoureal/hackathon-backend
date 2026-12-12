package indicator

import "fmt"

// Bank holds the closes of one (symbol, interval) and every calculator in use on it.
// The engine owns one Bank per (symbol, interval) and passes the symbol's
// Snapshot.Indicators map as out: Bank writes each ready value under its key and deletes
// keys that are not ready (absent = Unknown, D4). Not safe for concurrent use.
type Bank struct {
	series Series
	calcs  map[string]*entry // by CalcKey
}

type entry struct {
	key  string
	def  Def
	calc Calculator
	refs int
	vals []float64
	ok   bool
}

// NewBank returns an empty bank.
func NewBank() *Bank { return &Bank{calcs: map[string]*entry{}} }

// Len is the number of closes held (≤ Depth).
func (b *Bank) Len() int { return b.series.Len() }

// Acquire adds a reference to spec's calculator. A new calculator replays the held
// history, so a rule added on a warm symbol is warm at once. Its current values are
// written to out (may be nil).
func (b *Bank) Acquire(spec Spec, out map[string]float64) error {
	key := spec.CalcKey()
	if e, ok := b.calcs[key]; ok {
		e.refs++
		e.write(out) // a released output of a shared calculator is known again at once
		return nil
	}
	d, ok := defs[spec.Name]
	if !ok {
		return fmt.Errorf("indicator %q is not computed locally", spec.Name)
	}
	e := &entry{key: key, def: d, calc: d.New(spec.Params), refs: 1}
	for _, c := range b.series.Closes() {
		e.vals, e.ok = e.calc.Push(c)
	}
	b.calcs[key] = e
	e.write(out)
	return nil
}

// Release drops a reference; the last one removes the calculator and its keys from out.
func (b *Bank) Release(spec Spec, out map[string]float64) {
	key := spec.CalcKey()
	e, ok := b.calcs[key]
	if !ok {
		return
	}
	if e.refs--; e.refs > 0 {
		return
	}
	delete(b.calcs, key)
	for i := range max(1, len(e.def.Outputs)) {
		delete(out, outputKey(key, e.def, i))
	}
}

// Push appends one closed bar's close, updates every calculator and writes out.
func (b *Bank) Push(close float64, out map[string]float64) {
	b.series.Append(close)
	for _, e := range b.calcs {
		e.vals, e.ok = e.calc.Push(close)
		e.write(out)
	}
}

// Load pushes closes (oldest first): warm-up and boot replay (D6, D7).
func (b *Bank) Load(closes []float64, out map[string]float64) {
	for _, c := range closes {
		b.Push(c, out)
	}
}

func (e *entry) write(out map[string]float64) {
	if out == nil {
		return
	}
	for i := range max(1, len(e.def.Outputs)) {
		k := outputKey(e.key, e.def, i)
		if e.ok {
			out[k] = e.vals[i]
		} else {
			delete(out, k)
		}
	}
}
