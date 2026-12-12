package bootstrap

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hackathon-backend/app/condition"
	"hackathon-backend/app/marketdata/marketdatatest"
	"hackathon-backend/app/news"
	"hackathon-backend/app/rule"
	"hackathon-backend/internal/httpx"
)

func TestValidatorNewsAndEval(t *testing.T) {
	v := validator{}
	meta, err := v.Validate(json.RawMessage(`{"news":{}}`), []string{"AAPL"})
	if err != nil {
		t.Fatalf("valid news rule rejected: %v", err)
	}
	if meta.Kind != "news" {
		t.Fatalf("Kind = %q, want news", meta.Kind)
	}
	if _, err := v.Validate(json.RawMessage(`{"news":{}}`), []string{"EVAL:A"}); err == nil {
		t.Fatalf("expected EVAL: rejection for news rule")
	}
}

func TestRuleRouterRoutesNewsToNewsWorker(t *testing.T) {
	ctx := context.Background()
	nw := news.New(marketdatatest.NewClient(), nil, nil, nil)
	rr := ruleRouter{news: nw}

	r := rule.Rule{
		ID:        "r-news",
		UserID:    "u1",
		Kind:      "news",
		Symbols:   []string{"AAPL"},
		Condition: json.RawMessage(`{"news":{}}`),
		CreatedAt: time.Now(),
	}
	// News rule routes to news.Worker without touching engine.Engine.
	if err := rr.AddRule(ctx, r); err != nil {
		t.Fatalf("AddRule news: %v", err)
	}
	if err := nw.RemoveRule(ctx, r.ID); err != nil {
		t.Fatalf("RemoveRule news: %v", err)
	}
}

func TestOpenAPIConditionRefsRewritten(t *testing.T) {
	doc, err := httpx.OpenAPI(condition.JSONSchema())
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	s := string(doc)
	if strings.Contains(s, `"$ref":"#"`) || strings.Contains(s, `"$ref":"#/$defs`) {
		t.Fatalf("unrewritten $ref remains in OpenAPI doc")
	}
	if !strings.Contains(s, `"$ref":"#/components/schemas/Condition"`) {
		t.Fatalf("expected rewritten Condition $ref in OpenAPI doc")
	}
	if !strings.Contains(s, `"$ref":"#/components/schemas/Condition/$defs/operand"`) {
		t.Fatalf("expected rewritten operand $ref in OpenAPI doc")
	}
}
