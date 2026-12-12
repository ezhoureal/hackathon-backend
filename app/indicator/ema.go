package indicator

// ema is an exponential moving average with k = 2/(P+1), seeded with the SMA of the
// first P inputs (TA-Lib style). O(1) state.
type ema struct {
	p     int
	k     float64
	n     int
	sum   float64
	value float64
}

func newEMA(p int) *ema { return &ema{p: p, k: 2 / float64(p+1)} }

// push returns the EMA after x and whether it is seeded.
func (e *ema) push(x float64) (float64, bool) {
	if e.n < e.p {
		e.n++
		e.sum += x
		if e.n < e.p {
			return 0, false
		}
		e.value = e.sum / float64(e.p)
		return e.value, true
	}
	e.value += e.k * (x - e.value)
	return e.value, true
}

type emaCalc struct {
	e   *ema
	out [1]float64
}

func newEMACalc(p int) *emaCalc { return &emaCalc{e: newEMA(p)} }

func (c *emaCalc) Push(close float64) ([]float64, bool) {
	v, ok := c.e.push(close)
	if !ok {
		return nil, false
	}
	c.out[0] = v
	return c.out[:], true
}
