package condition

import (
	"sort"

	"hackathon-backend/app/marketdata"
)

// intervals is the supported interval table. Adding one is a line here plus warm-up
// support in marketdata/engine.
var intervals = map[marketdata.Interval]Mode{
	marketdata.Min1:  ModeStream,
	marketdata.Min5:  ModeStream,
	marketdata.Hour1: ModeStream,
	marketdata.Day1:  ModeDaily,
}

// Intervals lists supported intervals, shortest first.
func Intervals() []marketdata.Interval {
	out := make([]marketdata.Interval, 0, len(intervals))
	for iv := range intervals {
		out = append(out, iv)
	}
	sort.Slice(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

func rank(iv marketdata.Interval) int64 {
	if d := iv.Duration(); d > 0 {
		return int64(d)
	}
	return 1 << 62
}
