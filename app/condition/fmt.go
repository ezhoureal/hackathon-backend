package condition

import (
	"fmt"
	"strings"
)

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func list(xs []string) string { return strings.Join(xs, ", ") }
