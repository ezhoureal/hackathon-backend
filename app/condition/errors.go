package condition

// ValidationError is the one error type that maps to HTTP 400 (ruling L1; app/rule reuses
// it). Field is a JSON path into the request, e.g. "condition.all[1].left.indicator.interval"
// or "symbols[2]"; Reason says what is wrong and how to fix it.
type ValidationError struct {
	Field  string
	Reason string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return e.Field + ": " + e.Reason
}

func invalid(field, format string, args ...any) *ValidationError {
	return &ValidationError{Field: field, Reason: sprintf(format, args...)}
}
