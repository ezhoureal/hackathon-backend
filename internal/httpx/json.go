package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// MaxBodyBytes caps request bodies decoded by DecodeJSON.
const MaxBodyBytes = 1 << 20

// DecodeJSON decodes the request body into dst (unknown fields rejected, one JSON value only) and
// returns an error whose message is a 400 reason telling the client what to fix. hint describes
// the expected body, e.g. `{"name","symbols","condition"}`.
func DecodeJSON(c *gin.Context, dst any, hint string) error {
	body := http.MaxBytesReader(c.Writer, c.Request.Body, MaxBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return describeJSONError(err, hint)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("unexpected data after the JSON object; send exactly one JSON object %s", hint)
	}
	return nil
}

func describeJSONError(err error, hint string) error {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	var tooBig *http.MaxBytesError
	switch {
	case errors.Is(err, io.EOF):
		return fmt.Errorf("empty body; send a JSON object %s", hint)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("invalid JSON: unexpected end of input; send a JSON object %s", hint)
	case errors.As(err, &syntax):
		return fmt.Errorf("invalid JSON at byte %d: %s; send a JSON object %s", syntax.Offset, syntax.Error(), hint)
	case errors.As(err, &typ):
		if typ.Field == "" {
			return fmt.Errorf("body must be a JSON object %s, not %s", hint, typ.Value)
		}
		return fmt.Errorf("%s: must be %s, not %s", typ.Field, describeType(typ.Type.String()), typ.Value)
	case errors.As(err, &tooBig):
		return fmt.Errorf("body larger than %d bytes", tooBig.Limit)
	}
	if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return fmt.Errorf("unknown field %s; allowed fields: %s", field, strings.Trim(hint, "{}"))
	}
	return fmt.Errorf("invalid JSON: %v; send a JSON object %s", err, hint)
}

func describeType(goType string) string {
	if elem, ok := strings.CutPrefix(goType, "[]"); ok {
		return "an array of " + typeName(elem) + "s"
	}
	name := typeName(goType)
	if name == "object" || name == "array" {
		return "an " + name
	}
	return "a " + name
}

func typeName(goType string) string {
	switch {
	case goType == "string":
		return "string"
	case strings.HasPrefix(goType, "float"), strings.HasPrefix(goType, "int"), strings.HasPrefix(goType, "uint"):
		return "number"
	case goType == "bool":
		return "boolean"
	case strings.HasPrefix(goType, "[]"):
		return "array"
	}
	return "object"
}
