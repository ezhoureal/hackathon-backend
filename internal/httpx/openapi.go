package httpx

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

//go:embed openapi.json
var openAPIBase []byte

// OpenAPI returns the API description. If conditionSchema is non-nil it replaces
// components.schemas.Condition (generated from the app/condition registries, so a new operand or
// indicator appears here with no edit to this file); nil keeps the hand-written placeholder.
func OpenAPI(conditionSchema json.RawMessage) ([]byte, error) {
	if conditionSchema == nil {
		return openAPIBase, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(openAPIBase, &doc); err != nil {
		return nil, fmt.Errorf("openapi.json: %w", err)
	}
	var schema any
	if err := json.Unmarshal(conditionSchema, &schema); err != nil {
		return nil, fmt.Errorf("condition schema: %w", err)
	}
	rewriteConditionRefs(schema)
	doc["components"].(map[string]any)["schemas"].(map[string]any)["Condition"] = schema
	return json.Marshal(doc)
}

func rewriteConditionRefs(v any) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			if ref == "#" {
				x["$ref"] = "#/components/schemas/Condition"
			} else if rest, ok := strings.CutPrefix(ref, "#/"); ok {
				x["$ref"] = "#/components/schemas/Condition/" + rest
			}
		}
		for _, val := range x {
			rewriteConditionRefs(val)
		}
	case []any:
		for _, elem := range x {
			rewriteConditionRefs(elem)
		}
	}
}

// OpenAPIHandler serves doc as application/json (mount at GET /openapi.json).
func OpenAPIHandler(doc []byte) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", doc)
	}
}
