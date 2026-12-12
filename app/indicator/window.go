package indicator

// window is a fixed-size ring of the last n closes for windowed calculators. Values are
// re-read on every push (D8: O(P) recompute, no running sums).
type window struct {
	buf  []float64
	head int // index of the next write
	n    int // number of valid values, ≤ len(buf)
}

func newWindow(size int) *window { return &window{buf: make([]float64, size)} }

func (w *window) push(x float64) {
	w.buf[w.head] = x
	w.head = (w.head + 1) % len(w.buf)
	if w.n < len(w.buf) {
		w.n++
	}
}

func (w *window) full() bool { return w.n == len(w.buf) }

// at returns the i-th newest value (0 = latest).
func (w *window) at(i int) float64 {
	return w.buf[(w.head-1-i+2*len(w.buf))%len(w.buf)]
}

func (w *window) mean() float64 {
	var s float64
	for i := w.n - 1; i >= 0; i-- { // oldest first: ties with price decided like a plain sum
		s += w.at(i)
	}
	return s / float64(w.n)
}
