package indicator

import "math"

// bbands: middle = SMA(P), σ = population standard deviation over the same P closes
// (two-pass), upper/lower = middle ± sd·σ. Outputs: upper_band, middle_band, lower_band.
type bbands struct {
	w   *window
	sd  float64
	out [3]float64
}

func newBBands(p int, sd float64) *bbands { return &bbands{w: newWindow(p), sd: sd} }

func (c *bbands) Push(close float64) ([]float64, bool) {
	c.w.push(close)
	if !c.w.full() {
		return nil, false
	}
	m := c.w.mean()
	var ss float64
	for i := len(c.w.buf) - 1; i >= 0; i-- { // oldest first, like mean()
		x := c.w.at(i)
		ss += (x - m) * (x - m)
	}
	sigma := math.Sqrt(ss / float64(len(c.w.buf)))
	c.out = [3]float64{m + c.sd*sigma, m, m - c.sd*sigma}
	return c.out[:], true
}
