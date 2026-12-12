// Package condition parses rule conditions into an AST and evaluates them three-valued
// (D4) over (prev, cur) snapshots (D5). Operands and operators are registries: adding one
// is one entry plus its file.
package condition

// Tri is a three-valued truth value (Kleene logic).
type Tri int8

// Truth values. Unknown means "not enough data yet": it never fires and never resets.
const (
	False Tri = iota
	True
	Unknown
)

func (t Tri) String() string {
	switch t {
	case False:
		return "false"
	case True:
		return "true"
	default:
		return "unknown"
	}
}

// Edge applies the firing rule shared by every evaluator: fire on a known-false→true
// edge; True/False set the state; Unknown leaves it unchanged.
func Edge(wasTrue bool, t Tri) (fire, next bool) {
	switch t {
	case True:
		return !wasTrue, true
	case False:
		return false, false
	default:
		return false, wasTrue
	}
}
