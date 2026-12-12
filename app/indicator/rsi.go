package indicator

// rsi is Wilder's RSI: averages seeded with the mean of the first P gains/losses, then
// avg = (avg·(P−1) + x)/P. A flat series (both averages 0) gives 0, as TA-Lib does.
type rsi struct {
	p          int
	n          int // changes seen
	prev       float64
	havePrev   bool
	avgG, avgL float64
	out        [1]float64
}

func newRSI(p int) *rsi { return &rsi{p: p} }

func (c *rsi) Push(close float64) ([]float64, bool) {
	if !c.havePrev {
		c.prev, c.havePrev = close, true
		return nil, false
	}
	d := close - c.prev
	c.prev = close
	var g, l float64
	if d > 0 {
		g = d
	} else {
		l = -d
	}
	p := float64(c.p)
	if c.n < c.p {
		c.n++
		c.avgG += g
		c.avgL += l
		if c.n < c.p {
			return nil, false
		}
		c.avgG /= p
		c.avgL /= p
	} else {
		c.avgG = (c.avgG*(p-1) + g) / p
		c.avgL = (c.avgL*(p-1) + l) / p
	}
	if s := c.avgG + c.avgL; s > 0 {
		c.out[0] = 100 * c.avgG / s
	} else {
		c.out[0] = 0
	}
	return c.out[:], true
}
