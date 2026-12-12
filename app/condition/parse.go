package condition

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
)

// Limits on condition size.
const (
	MaxDepth = 16
	MaxNodes = 200
)

const rootPath = "condition"

// Parse validates a rule's "condition" JSON and returns the evaluator and its dependencies.
// Any problem is a *ValidationError whose Field is a JSON path starting with "condition";
// parsing stops at the first problem so the reason is deterministic.
func Parse(raw json.RawMessage) (Condition, Deps, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, Deps{}, invalid(rootPath, `missing; e.g. {"left": {"price": {}}, "op": "gt", "right": {"value": 1.085}}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, Deps{}, invalid(rootPath, "invalid JSON: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, Deps{}, invalid(rootPath, "invalid JSON: trailing data after the condition")
	}
	p := &parser{deps: newDepsBuilder()}
	n, err := p.node(v, rootPath, 1)
	if err != nil {
		return nil, Deps{}, err
	}
	d := p.deps.build()
	if err := checkModes(d); err != nil {
		return nil, Deps{}, err
	}
	return root{n}, d, nil
}

type parser struct {
	nodes int
	deps  *depsBuilder
}

var nodeKeys = map[string]bool{"all": true, "any": true, "news": true, "left": true, "op": true, "right": true}

func (p *parser) node(v any, path string, depth int) (node, error) {
	p.nodes++
	if depth > MaxDepth || p.nodes > MaxNodes {
		return nil, invalid(path, "condition too deep or too large (max depth %d, max %d nodes)", MaxDepth, MaxNodes)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, invalid(path, `must be an object: {"all": [...]}, {"any": [...]} or {"left": ..., "op": ..., "right": ...}`)
	}
	for _, k := range sortedKeys(m) {
		if !nodeKeys[k] {
			return nil, invalid(path+"."+k, "unknown key; allowed: all, any, news, left, op, right")
		}
	}
	_, hasAll := m["all"]
	_, hasAny := m["any"]
	_, hasNews := m["news"]
	_, hasL := m["left"]
	_, hasOp := m["op"]
	_, hasR := m["right"]
	isCmp := hasL || hasOp || hasR
	switch {
	case hasNews && (depth > 1 || hasAll || hasAny || isCmp):
		return nil, invalid(path, `"news" cannot be combined with all, any, or comparisons`)
	case hasNews:
		newsObj, ok := m["news"].(map[string]any)
		if !ok || len(newsObj) != 0 {
			return nil, invalid(path+".news", "must be an empty object {}")
		}
		p.deps.news = true
		return newsNode{}, nil
	case hasAll && hasAny, (hasAll || hasAny) && isCmp:
		return nil, invalid(path, `a node is either "all", "any" or a comparison {"left","op","right"}, not several`)
	case hasAll || hasAny:
		key := "all"
		if hasAny {
			key = "any"
		}
		arr, ok := m[key].([]any)
		if !ok || len(arr) == 0 {
			return nil, invalid(path+"."+key, "must be a non-empty array of conditions")
		}
		kids := make([]node, len(arr))
		for i, c := range arr {
			n, err := p.node(c, path+"."+key+"["+strconv.Itoa(i)+"]", depth+1)
			if err != nil {
				return nil, err
			}
			kids[i] = n
		}
		if hasAll {
			return allNode(kids), nil
		}
		return anyNode(kids), nil
	case !isCmp:
		return nil, invalid(path, `expected "all", "any" or a comparison {"left","op","right"}`)
	}
	for _, k := range []string{"left", "op", "right"} {
		if _, ok := m[k]; !ok {
			return nil, invalid(path+"."+k, "missing; a comparison needs left, op and right")
		}
	}
	opName, _ := m["op"].(string)
	op, ok := operators[opName]
	if !ok {
		return nil, invalid(path+".op", "unknown operator %s; supported: %s", quote(m["op"]), list(OperatorNames()))
	}
	if op.cross {
		p.deps.cross = true
	}
	l, err := p.operand(m["left"], path+".left")
	if err != nil {
		return nil, err
	}
	r, err := p.operand(m["right"], path+".right")
	if err != nil {
		return nil, err
	}
	if l.Label() == "" && r.Label() == "" {
		return nil, invalid(path, "comparison of two constants is always true or always false; compare price, an indicator or a field")
	}
	return &cmpNode{l: l, r: r, op: op}, nil
}

func (p *parser) operand(v any, path string) (Operand, error) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return nil, invalid(path, "operand must be an object with exactly one of: %s", list(OperandNames()))
	}
	for name, arg := range m {
		parse, ok := operands[name]
		if !ok {
			return nil, invalid(path, "unknown operand %q; supported: %s", name, list(OperandNames()))
		}
		return parse(arg, path+"."+name, p.deps)
	}
	panic("unreachable")
}

// checkModes enforces ruling L2: intraday indicators cannot be mixed with daily data.
func checkModes(d Deps) error {
	if d.Mode != ModeDaily {
		return nil
	}
	for _, iv := range d.Intervals {
		if intervals[iv] == ModeStream {
			return invalid(rootPath, "mixes intraday interval %s with daily data (a 1day indicator or a field); a rule is either stream (price and %s indicators) or daily (1day indicators, fields, price = daily close)", iv, list(streamIntervals()))
		}
	}
	return nil
}

func streamIntervals() []string {
	var out []string
	for _, iv := range Intervals() {
		if intervals[iv] == ModeStream {
			out = append(out, string(iv))
		}
	}
	return out
}
