package condition

// Condition is a parsed, validated rule condition. It is immutable and safe for
// concurrent use: crossings are pure functions of (prev, cur) (D5).
type Condition interface {
	// Eval evaluates on cur, with prev the previous snapshot of the same symbol (nil when
	// there is none: a crossing is then Unknown). Allocation-free.
	Eval(prev, cur *Snapshot, fields FieldSource, symbol string) Tri
	// Values captures every non-constant operand that is known on cur, by label. Call it
	// only when the rule fires.
	Values(cur *Snapshot, fields FieldSource, symbol string) map[string]float64
}

type node interface {
	eval(prev, cur *Snapshot, f FieldSource, sym string) Tri
	collect(cur *Snapshot, f FieldSource, sym string, out map[string]float64)
}

type root struct{ n node }

type newsNode struct{}

func (newsNode) eval(_, _ *Snapshot, _ FieldSource, _ string) Tri                   { return False }
func (newsNode) collect(_ *Snapshot, _ FieldSource, _ string, _ map[string]float64) {}

func (r root) Eval(prev, cur *Snapshot, f FieldSource, sym string) Tri {
	return r.n.eval(prev, cur, f, sym)
}

func (r root) Values(cur *Snapshot, f FieldSource, sym string) map[string]float64 {
	out := map[string]float64{}
	r.n.collect(cur, f, sym, out)
	return out
}

// allNode is Kleene AND: any False → False; else any Unknown → Unknown; else True.
type allNode []node

func (a allNode) eval(prev, cur *Snapshot, f FieldSource, sym string) Tri {
	res := True
	for _, n := range a {
		switch n.eval(prev, cur, f, sym) {
		case False:
			return False
		case Unknown:
			res = Unknown
		}
	}
	return res
}

func (a allNode) collect(cur *Snapshot, f FieldSource, sym string, out map[string]float64) {
	for _, n := range a {
		n.collect(cur, f, sym, out)
	}
}

// anyNode is Kleene OR: any True → True; else any Unknown → Unknown; else False.
type anyNode []node

func (a anyNode) eval(prev, cur *Snapshot, f FieldSource, sym string) Tri {
	res := False
	for _, n := range a {
		switch n.eval(prev, cur, f, sym) {
		case True:
			return True
		case Unknown:
			res = Unknown
		}
	}
	return res
}

func (a anyNode) collect(cur *Snapshot, f FieldSource, sym string, out map[string]float64) {
	for _, n := range a {
		n.collect(cur, f, sym, out)
	}
}

type cmpNode struct {
	l, r Operand
	op   operator
}

// compare applies cmp on one snapshot. missing=true means a field path is absent, which
// makes the comparison False whatever the other side is (spec).
func (c *cmpNode) compare(s *Snapshot, f FieldSource, sym string) (t Tri, missing bool) {
	l, r := c.l.Value(s, f, sym), c.r.Value(s, f, sym)
	switch {
	case l.St == Missing || r.St == Missing:
		return False, true
	case l.St == StatusUnknown || r.St == StatusUnknown:
		return Unknown, false
	case c.op.cmp(l.X, r.X):
		return True, false
	default:
		return False, false
	}
}

func (c *cmpNode) eval(prev, cur *Snapshot, f FieldSource, sym string) Tri {
	now, _ := c.compare(cur, f, sym)
	if !c.op.cross || now != True {
		return now // plain comparison; a crossing is never True unless now is True
	}
	if prev == nil {
		return Unknown
	}
	before, missing := c.compare(prev, f, sym)
	switch {
	case missing:
		return False
	case before == False:
		return True
	case before == True:
		return False
	default:
		return Unknown
	}
}

func (c *cmpNode) collect(cur *Snapshot, f FieldSource, sym string, out map[string]float64) {
	for _, o := range [2]Operand{c.l, c.r} {
		if lbl := o.Label(); lbl != "" {
			if v := o.Value(cur, f, sym); v.St == OK {
				out[lbl] = v.X
			}
		}
	}
}
