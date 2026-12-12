package condition

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// DecodeDoc decodes an endpoint response for Lookup (numbers kept exact).
func DecodeDoc(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Lookup walks inner (the path inside one endpoint's response, e.g. "earnings.0.surprise_prc")
// through doc. Object keys match literally; on arrays a segment is a 0-based index. The leaf
// must be a finite number or a numeric string. Anything else is missing (ok=false).
func Lookup(doc any, inner string) (float64, bool) {
	cur := doc
	for seg := range strings.SplitSeq(inner, ".") {
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[seg]
			if !ok {
				return 0, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != seg {
				return 0, false
			}
			cur = v[i]
		default:
			return 0, false
		}
	}
	switch v := cur.(type) {
	case json.Number:
		return finite(strconv.ParseFloat(v.String(), 64))
	case float64:
		return finite(v, nil)
	case string:
		return finite(strconv.ParseFloat(strings.TrimSpace(v), 64))
	}
	return 0, false
}

func finite(x float64, err error) (float64, bool) {
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
		return 0, false
	}
	return x, true
}

// number accepts json.Number (Parse decodes with UseNumber) or float64.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		return finite(strconv.ParseFloat(x.String(), 64))
	case float64:
		return finite(x, nil)
	}
	return 0, false
}

// quote renders a JSON value for an error message.
func quote(v any) string {
	if v == nil {
		return "null"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(b)
}
