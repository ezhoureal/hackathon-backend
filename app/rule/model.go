// Package rule is the rules API: create, list, delete. It persists rules through the store writer
// and activates them in the engine. Condition grammar and evaluation live elsewhere; this package
// sees conditions as raw JSON and talks to them through Validator.
package rule

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Rule is a persisted rule. Condition is the submitted JSON (compacted); consumers parse it.
type Rule struct {
	ID        string
	UserID    string
	Name      string
	Kind      string // from Validator ("stream", "daily", ...); informational
	Symbols   []string
	Condition json.RawMessage
	CreatedAt time.Time
}

// RuleMeta is what validation learned about a condition.
type RuleMeta struct {
	Kind string
}

// Validator checks a condition against the symbols it will run on. Any error is a 400 and its
// Error() is the reason shown to the client, so it should name the JSON path and the fix
// (e.g. "condition.all[1].left.indicator.interval: unsupported interval \"13min\"; use one of ...").
// Implemented by an adapter over app/condition, wired in main.
type Validator interface {
	Validate(raw json.RawMessage, symbols []string) (RuleMeta, error)
}

// Engine activates and deactivates rules. Implemented by app/engine, wired in main.
//
// AddRule returns a *RejectedError (see Reject) for client-fixable rejections such as the WebSocket
// symbol cap; any other error is a 500. RemoveRule must be idempotent and return only after the
// engine has stopped evaluating the rule (so every alert it produced is already queued to the
// writer ahead of the delete).
type Engine interface {
	AddRule(ctx context.Context, r Rule) error
	RemoveRule(ctx context.Context, ruleID string) error
}

// RejectedError is a client-fixable rejection from the engine; Reason becomes the 400 body.
type RejectedError struct{ Reason string }

func (e *RejectedError) Error() string { return e.Reason }

// Reject returns a *RejectedError with reason.
func Reject(reason string) error { return &RejectedError{Reason: reason} }

// InvalidError is any client error the service returns; the controller maps it to 400.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// ErrNotFound means no such rule for this user.
var ErrNotFound = errors.New("rule not found")

// CreateRequest is the body of POST /users/{user_id}/rules.
type CreateRequest struct {
	Name      string          `json:"name"`
	Symbols   []string        `json:"symbols"`
	Condition json.RawMessage `json:"condition"`
}
