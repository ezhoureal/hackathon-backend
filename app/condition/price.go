package condition

type priceOperand struct{}

func parsePrice(arg any, path string, d *depsBuilder) (Operand, error) {
	m, ok := arg.(map[string]any)
	if !ok || len(m) != 0 {
		return nil, invalid(path, "must be an empty object: {\"price\": {}}")
	}
	d.price = true
	return priceOperand{}, nil
}

func (priceOperand) Value(s *Snapshot, _ FieldSource, _ string) Val {
	if !s.HasPrice {
		return Val{St: StatusUnknown}
	}
	return Val{X: s.Price}
}

func (priceOperand) Label() string { return "price" }
