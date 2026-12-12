package indicator

// macd: line = ema_fast − ema_slow; signal = EMA(signal_period) of the line, seeded with
// the SMA of its first values; hist = line − signal. Outputs: macd, macd_signal, macd_hist.
type macd struct {
	fast, slow, signal *ema
	out                [3]float64
}

func newMACD(fast, slow, signal int) *macd {
	return &macd{fast: newEMA(fast), slow: newEMA(slow), signal: newEMA(signal)}
}

func (c *macd) Push(close float64) ([]float64, bool) {
	f, okF := c.fast.push(close)
	s, okS := c.slow.push(close)
	if !okF || !okS {
		return nil, false
	}
	line := f - s
	sig, ok := c.signal.push(line)
	if !ok {
		return nil, false
	}
	c.out = [3]float64{line, sig, line - sig}
	return c.out[:], true
}
