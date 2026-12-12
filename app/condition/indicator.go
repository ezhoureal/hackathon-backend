package condition

import (
	"math"
	"regexp"
	"sort"

	"hackathon-backend/app/indicator"
	"hackathon-backend/app/marketdata"
)

type indicatorOperand struct {
	spec indicator.Spec
	key  string
}

var identRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func parseIndicator(arg any, path string, d *depsBuilder) (Operand, error) {
	m, ok := arg.(map[string]any)
	if !ok {
		return nil, invalid(path, `must be an object, e.g. {"name": "rsi", "interval": "1day", "time_period": 14}`)
	}
	name, ok := m["name"].(string)
	if !ok || name == "" {
		return nil, invalid(path+".name", `missing; give an indicator name, e.g. "rsi"`)
	}
	ivRaw, present := m["interval"]
	ivStr, _ := ivRaw.(string)
	iv := marketdata.Interval(ivStr)
	if _, ok := intervals[iv]; !ok {
		if !present {
			return nil, invalid(path+".interval", "missing; supported: %s", list(intervalNames()))
		}
		return nil, invalid(path+".interval", "unsupported interval %s; supported: %s", quote(ivRaw), list(intervalNames()))
	}
	var out string
	if o, present := m["output"]; present {
		s, ok := o.(string)
		if !ok || s == "" {
			return nil, invalid(path+".output", "must be a non-empty string naming an output of the indicator")
		}
		out = s
	}

	var spec indicator.Spec
	var err error
	if def, ok := indicator.Lookup(name); ok {
		spec, err = localSpec(def, m, iv, out, path)
	} else {
		spec, err = remoteSpec(name, m, iv, out, path)
	}
	if err != nil {
		return nil, err
	}
	key := spec.Key()
	d.specs[key] = spec
	return indicatorOperand{spec: spec, key: key}, nil
}

func localSpec(def indicator.Def, m map[string]any, iv marketdata.Interval, out, path string) (indicator.Spec, error) {
	params := make(map[string]float64, len(def.Params))
	keys := sortedKeys(m)
	for _, k := range keys {
		if k == "name" || k == "interval" || k == "output" {
			continue
		}
		v := m[k]
		if want, ok := def.Fixed[k]; ok {
			if s, _ := v.(string); s != want {
				return indicator.Spec{}, invalid(path+"."+k, "only %q is supported for %s, got %s", want, def.Name, quote(v))
			}
			continue
		}
		p, ok := def.Param(k)
		if !ok {
			return indicator.Spec{}, invalid(path+"."+k, "unknown parameter for %s; allowed: %s", def.Name, list(def.ParamNames()))
		}
		x, ok := number(v)
		if !ok || x < p.Min || x > p.Max || (p.Int && x != math.Trunc(x)) {
			kind := "a number"
			if p.Int {
				kind = "an integer"
			}
			return indicator.Spec{}, invalid(path+"."+k, "must be %s between %g and %g, got %s", kind, p.Min, p.Max, quote(v))
		}
		params[k] = x
	}
	for _, p := range def.Params {
		if _, ok := params[p.Name]; !ok {
			params[p.Name] = p.Default
		}
	}
	if def.Check != nil {
		if err := def.Check(params); err != nil {
			return indicator.Spec{}, invalid(path, "%s", err.Error())
		}
	}
	switch {
	case len(def.Outputs) == 0 && out != "" && out != def.Name:
		return indicator.Spec{}, invalid(path+".output", "%s has a single output; remove \"output\"", def.Name)
	case len(def.Outputs) == 0:
		out = ""
	case out == "":
		out = def.Default
	default:
		found := false
		for _, o := range def.Outputs {
			found = found || o == out
		}
		if !found {
			return indicator.Spec{}, invalid(path+".output", "%s has outputs %s; got %q", def.Name, list(def.Outputs), out)
		}
	}
	return indicator.Spec{Name: def.Name, Interval: iv, Params: params, Output: out}, nil
}

// remoteSpec accepts any syntactically valid Twelve Data indicator on 1day (ruling L11).
// Parameters are passed through; the API decides whether they are valid.
func remoteSpec(name string, m map[string]any, iv marketdata.Interval, out, path string) (indicator.Spec, error) {
	if iv != marketdata.Day1 {
		return indicator.Spec{}, invalid(path+".name", "indicator %q is not available on %s; stream intervals support %s (any Twelve Data indicator is accepted on 1day)", name, iv, list(indicator.Names()))
	}
	if !identRe.MatchString(name) {
		return indicator.Spec{}, invalid(path+".name", "%q is not a valid indicator name; use the Twelve Data endpoint name in lower case, e.g. \"stoch\", \"adx\", \"willr\"", name)
	}
	params := map[string]float64{}
	for _, k := range sortedKeys(m) {
		if k == "name" || k == "interval" || k == "output" {
			continue
		}
		if !identRe.MatchString(k) {
			return indicator.Spec{}, invalid(path+"."+k, "not a valid parameter name; use Twelve Data's parameter names, e.g. time_period")
		}
		x, ok := number(m[k])
		if !ok {
			return indicator.Spec{}, invalid(path+"."+k, "only numeric parameters can be passed to Twelve Data indicators; remove it to use the API default")
		}
		params[k] = x
	}
	return indicator.Spec{Name: name, Interval: iv, Params: params, Output: out}, nil
}

func (o indicatorOperand) Value(s *Snapshot, _ FieldSource, _ string) Val {
	v, ok := s.Indicators[o.key]
	if !ok {
		return Val{St: StatusUnknown}
	}
	return Val{X: v}
}

func (o indicatorOperand) Label() string { return o.key }

func intervalNames() []string {
	var out []string
	for _, iv := range Intervals() {
		out = append(out, string(iv))
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
