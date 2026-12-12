package indicator

// Series is a ring of the last Depth closes of one (symbol, interval), oldest dropped first.
type Series struct {
	buf  [Depth]float64
	head int
	n    int
}

// Append adds the close of a newly closed bar.
func (s *Series) Append(close float64) {
	s.buf[s.head] = close
	s.head = (s.head + 1) % Depth
	if s.n < Depth {
		s.n++
	}
}

// Len is the number of closes held.
func (s *Series) Len() int { return s.n }

// At returns the i-th newest close (0 = latest). It panics if i ≥ Len().
func (s *Series) At(i int) float64 {
	if i < 0 || i >= s.n {
		panic("indicator: Series index out of range")
	}
	return s.buf[(s.head-1-i+2*Depth)%Depth]
}

// Closes returns the held closes, oldest first.
func (s *Series) Closes() []float64 {
	out := make([]float64, s.n)
	for i := range out {
		out[i] = s.At(s.n - 1 - i)
	}
	return out
}
