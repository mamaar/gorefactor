// Package toolcall writes calls of gorefactor's MCP tools into diagnostics.
package toolcall

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Arg is one argument of a call.
type Arg struct {
	Name  string
	Value any
}

// Format returns the tool's name and its arguments as a JSON object, in order.
func Format(tool string, args ...Arg) string {
	fields := make([]string, len(args))

	for i, a := range args {
		value, err := json.Marshal(a.Value)
		if err != nil {
			panic(fmt.Sprintf("marshal argument %s of %s: %v", a.Name, tool, err))
		}

		fields[i] = fmt.Sprintf("%q:%s", a.Name, value)
	}

	return tool + " {" + strings.Join(fields, ",") + "}"
}
