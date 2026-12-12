package httpx

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const msLayout = "2006-01-02T15:04:05.000Z"

// FormatTime renders t as RFC 3339 in UTC with millisecond precision, e.g.
// 2026-12-12T15:00:00.480Z; sub-millisecond precision is kept if present.
func FormatTime(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()%int(time.Millisecond) == 0 {
		return t.Format(msLayout)
	}
	return t.Format(time.RFC3339Nano)
}

// ParseSince parses a `since` query value: RFC 3339 (fraction and offset optional; a space in place
// of an unescaped '+' is accepted), a date (2026-12-12, midnight UTC), or unix seconds or
// milliseconds (values above 1e11 are milliseconds), possibly fractional.
func ParseSince(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("since: empty; use RFC 3339 like 2026-12-12T15:00:00Z or unix seconds/milliseconds")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
		if n > 1e11 {
			return time.UnixMilli(n).UTC(), nil
		}
		return time.Unix(n, 0).UTC(), nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 0 {
		if f > 1e11 {
			return time.UnixMilli(0).Add(time.Duration(f * float64(time.Millisecond))).UTC(), nil
		}
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)).UTC(), nil
	}
	fixed := strings.ReplaceAll(s, " ", "+")
	if t, err := time.Parse(time.RFC3339Nano, fixed); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("since: %q is not a valid time; use RFC 3339 like 2026-12-12T15:00:00Z or unix seconds/milliseconds", s)
}
