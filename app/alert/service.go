package alert

import (
	"context"
	"fmt"
)

// Limits on one alerts query.
const (
	DefaultLimit = 1000
	MaxLimit     = 10_000
)

// InvalidError is a client error; the controller maps it to 400.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

// Service applies query defaults and limits.
type Service struct {
	repo *Repository
}

// NewService returns a Service.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// List returns a user's alerts per q. Limit 0 means DefaultLimit.
func (s *Service) List(ctx context.Context, q Query) ([]Alert, error) {
	switch {
	case q.Limit == 0:
		q.Limit = DefaultLimit
	case q.Limit < 0 || q.Limit > MaxLimit:
		return nil, &InvalidError{Msg: fmt.Sprintf("limit: must be between 1 and %d", MaxLimit)}
	}
	return s.repo.Find(ctx, q)
}
