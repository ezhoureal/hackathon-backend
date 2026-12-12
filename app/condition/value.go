package condition

type valueOperand float64

func parseValue(arg any, path string, _ *depsBuilder) (Operand, error) {
	x, ok := number(arg)
	if !ok {
		return nil, invalid(path, "must be a finite number, e.g. {\"value\": 1.085}")
	}
	return valueOperand(x), nil
}

func (v valueOperand) Value(*Snapshot, FieldSource, string) Val { return Val{X: float64(v)} }
func (v valueOperand) Label() string                            { return "" }
