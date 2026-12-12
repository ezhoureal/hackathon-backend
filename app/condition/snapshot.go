package condition

// Snapshot is the state of one symbol at one evaluation point: the latest tick (stream)
// or the latest closed daily candle (daily), plus indicator values by Spec.Key().
// An absent indicator key means Unknown (not warm, or not fetched).
type Snapshot struct {
	Price      float64
	HasPrice   bool
	Indicators map[string]float64
}

// FieldSource serves fundamentals by full field path ("earnings.earnings.0.surprise_prc").
// ok=false means the path does not exist for the symbol (comparison is False, per spec);
// ready=false means the document is not loaded (Unknown).
type FieldSource interface {
	Field(symbol, path string) (v float64, ok bool, ready bool)
}
