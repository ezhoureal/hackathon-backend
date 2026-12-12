package indicator

// sma is the simple moving average of the last P closes.
type sma struct {
	w   *window
	out [1]float64
}

func newSMA(p int) *sma { return &sma{w: newWindow(p)} }

func (c *sma) Push(close float64) ([]float64, bool) {
	c.w.push(close)
	if !c.w.full() {
		return nil, false
	}
	c.out[0] = c.w.mean()
	return c.out[:], true
}
