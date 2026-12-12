package condition

import (
	"sort"
)

// Status of one operand value.
type Status int8

// Operand statuses. Missing (field path absent) beats Unknown beats OK inside a comparison.
const (
	OK Status = iota
	StatusUnknown
	Missing
)

// Val is an operand's value at one snapshot.
type Val struct {
	X  float64
	St Status
}

// Operand is one side of a comparison.
type Operand interface {
	Value(s *Snapshot, f FieldSource, symbol string) Val
	// Label is the key of the value in an alert's "values"; "" for constants.
	Label() string
}

// operandParser parses the argument of {"<name>": arg} at path and records dependencies.
type operandParser func(arg any, path string, d *depsBuilder) (Operand, error)

// operands is the operand registry. A new operand = one file + one line here.
var operands = map[string]operandParser{
	"value":     parseValue,
	"price":     parsePrice,
	"indicator": parseIndicator,
	"field":     parseField,
}

// OperandNames lists the registered operands, sorted.
func OperandNames() []string {
	out := make([]string, 0, len(operands))
	for k := range operands {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
