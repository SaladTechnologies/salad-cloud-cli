package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/saladtechnologies/salad-cloud-cli/internal/api"
)

// redactUsage is --redact's help line, the same on every command that takes it.
const redactUsage = "print " + api.Redacted + " in place of secret values (environment variables, credentials, " +
	"header values) in json and yaml; tables hide these values"

// redactOption is --redact on a command that prints a container group.
type redactOption struct{ on bool }

// addRedactFlag binds --redact to r. Only the commands that print a container group take it: the printer's rule is
// shared by the whole run, and no other command's output (logs, webhook-secret get) must ever pass through it.
func addRedactFlag(cmd *cobra.Command, r *redactOption) {
	cmd.Flags().BoolVar(&r.on, "redact", false, redactUsage)
}

// apply sets --redact's rule on app's printer when the flag is given: the rule --debug=body redacts by, and its
// marker.
func (r redactOption) apply(app *App) {
	if r.on {
		app.printer.Redact(api.SecretField, api.Redacted)
	}
}

// warnRedactedValues warns, before body is sent, about each secret field whose value is the marker --redact prints:
// output of get --redact piped back into a write would replace the real secret with the marker. The value is sent
// as written; the line names the field, never a value. body is the JSON request; one that does not decode warns of
// nothing.
func warnRedactedValues(w io.Writer, body []byte) {
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return
	}
	var paths []string
	collectRedactedValues(doc, "", "", "", &paths)
	for _, p := range paths {
		fprintf(w, "warning: sending %s as \"%s\", the marker --redact prints in place of a secret; "+
			"check that this is the value you want\n", p, api.Redacted)
	}
}

// collectRedactedValues appends the path of every string in v that is a secret by api.SecretField and equals the
// marker. key and parent are as --debug=body reads them (an array's elements sit under the array's own field); path
// is v's dotted path, with a list element named by its "name" field when it has one (headers[name=Authorization]),
// else by its index.
func collectRedactedValues(v any, path, key, parent string, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			child := k
			if path != "" {
				child = path + "." + k
			}
			collectRedactedValues(t[k], child, k, key, out)
		}
	case []any:
		for i, e := range t {
			collectRedactedValues(e, path+elementLabel(e, i), key, key, out)
		}
	case string:
		if t == api.Redacted && api.SecretField(key, parent) {
			*out = append(*out, path)
		}
	}
}

// elementLabel is a list element's path segment: [name=<name>] when it is an object with a string name, else [<i>].
func elementLabel(e any, i int) string {
	if m, ok := e.(map[string]any); ok {
		if name, ok := m["name"].(string); ok {
			return fmt.Sprintf("[name=%s]", name)
		}
	}
	return "[" + strconv.Itoa(i) + "]"
}
