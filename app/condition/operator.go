package condition

import "sort"

type operator struct {
	cmp   func(l, r float64) bool
	cross bool // true: the base comparison went from false (prev) to true (cur)
}

// operators is the operator registry. A new operator = one line here.
var operators = map[string]operator{
	"gt":            {cmp: func(l, r float64) bool { return l > r }},
	"gte":           {cmp: func(l, r float64) bool { return l >= r }},
	"lt":            {cmp: func(l, r float64) bool { return l < r }},
	"lte":           {cmp: func(l, r float64) bool { return l <= r }},
	"crosses_above": {cmp: func(l, r float64) bool { return l > r }, cross: true}, // prev l ≤ r, cur l > r
	"crosses_below": {cmp: func(l, r float64) bool { return l < r }, cross: true}, // prev l ≥ r, cur l < r
}

// OperatorNames lists the registered operators in a stable, readable order.
func OperatorNames() []string {
	order := map[string]int{"gt": 0, "gte": 1, "lt": 2, "lte": 3, "crosses_above": 4, "crosses_below": 5}
	out := make([]string, 0, len(operators))
	for k := range operators {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		oi, iok := order[out[i]]
		oj, jok := order[out[j]]
		if iok && jok {
			return oi < oj
		}
		if iok != jok {
			return iok
		}
		return out[i] < out[j]
	})
	return out
}
