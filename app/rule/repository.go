package rule

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"hackathon-backend/internal/store"
)

// Repository reads rules from the read pool and writes them through the single writer.
type Repository struct {
	read   *sql.DB
	writer *store.Writer
}

// NewRepository returns a Repository over s.
func NewRepository(s *store.Store) *Repository {
	return &Repository{read: s.Read, writer: s.Writer}
}

// Insert commits r (FlushNow) and returns after the commit.
func (r *Repository) Insert(ctx context.Context, ru Rule) error {
	return r.writer.SubmitWait(ctx, store.WriteOp{Rules: []store.RuleRow{{
		RuleID: ru.ID, UserID: ru.UserID, Name: ru.Name, Kind: ru.Kind,
		Symbols: ru.Symbols, Condition: ru.Condition, CreatedAt: ru.CreatedAt,
	}}})
}

// Delete commits the deletion of the rule, its rule_state and news_seen rows. Alerts are kept.
func (r *Repository) Delete(ctx context.Context, ruleID string) error {
	return r.writer.SubmitWait(ctx, store.WriteOp{DeleteRules: []string{ruleID}})
}

const selectRule = `SELECT rule_id, user_id, name, kind, symbols, condition, created_at FROM rules`

// Get returns the rule with id ruleID, or ErrNotFound.
func (r *Repository) Get(ctx context.Context, ruleID string) (Rule, error) {
	rules, err := r.query(ctx, selectRule+` WHERE rule_id = ?`, ruleID)
	if err != nil {
		return Rule{}, err
	}
	if len(rules) == 0 {
		return Rule{}, ErrNotFound
	}
	return rules[0], nil
}

// ListByUser returns a user's rules, oldest first; never nil.
func (r *Repository) ListByUser(ctx context.Context, userID string) ([]Rule, error) {
	rules, err := r.query(ctx, selectRule+` WHERE user_id = ? ORDER BY created_at, rule_id`, userID)
	if rules == nil && err == nil {
		rules = []Rule{}
	}
	return rules, err
}

// All returns every rule (engine boot, daily worker), oldest first.
func (r *Repository) All(ctx context.Context) ([]Rule, error) {
	return r.query(ctx, selectRule+` ORDER BY created_at, rule_id`)
}

func (r *Repository) query(ctx context.Context, q string, args ...any) ([]Rule, error) {
	rows, err := r.read.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var ru Rule
		var symbols, cond string
		var created int64
		if err := rows.Scan(&ru.ID, &ru.UserID, &ru.Name, &ru.Kind, &symbols, &cond, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(symbols), &ru.Symbols); err != nil {
			return nil, fmt.Errorf("rule %s: symbols: %w", ru.ID, err)
		}
		ru.Condition = json.RawMessage(cond)
		ru.CreatedAt = store.FromNanos(created)
		out = append(out, ru)
	}
	return out, rows.Err()
}
