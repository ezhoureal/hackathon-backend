package indicator

// roc is the rate of change in percent: 100·(close − close[P])/close[P].
// A zero base close is reported as not ready rather than ±Inf.
type roc struct {
	w   *window // P+1 closes
	out [1]float64
}

func newROC(p int) *roc { return &roc{w: newWindow(p + 1)} }

func (c *roc) Push(close float64) ([]float64, bool) {
	c.w.push(close)
	if !c.w.full() {
		return nil, false
	}
	base := c.w.at(len(c.w.buf) - 1)
	if base == 0 {
		return nil, false
	}
	c.out[0] = 100 * (close - base) / base
	return c.out[:], true
}
