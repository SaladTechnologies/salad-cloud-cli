package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/saladtechnologies/salad-cloud-cli/internal/clierr"
)

// redactSentinels are the secret values redactGroup holds. Each would be printed by get without --redact.
func redactSentinels() []string {
	return []string{
		"SentinelEnvRedact1", "SentinelEnvNamedName2", "SentinelEnvDotted3", "SentinelProbeHeader4",
		"SentinelLogHeader5", "SentinelLogPassword6", "SentinelAxiomToken7", "SentinelDatadogKey8",
		"SentinelNewRelicKey9", "SentinelSplunkToken10",
	}
}

// redactGroup is a group holding a secret in every place a group document can: environment variables (one named
// "name", one with dots, one null), a probe header, and each log sink's credential, plus a logging header.
const redactGroup = `{"name":"my-app","version":1,"pending_change":false,"replicas":1,` +
	`"container":{"image":"docker.io/library/busybox:1.37",` +
	`"environment_variables":{"API_KEY":"SentinelEnvRedact1","name":"SentinelEnvNamedName2",` +
	`"dotted.var":"SentinelEnvDotted3","UNSET":null},` +
	`"logging":{"axiom":{"host":"api.axiom.co","api_token":"SentinelAxiomToken7","dataset":"logs"},` +
	`"datadog":{"host":"datadoghq.com","api_key":"SentinelDatadogKey8","tags":[{"name":"env","value":"prod"}]},` +
	`"new_relic":{"host":"log-api.newrelic.com","ingestion_key":"SentinelNewRelicKey9"},` +
	`"splunk":{"host":"splunk.example.com","token":"SentinelSplunkToken10"},` +
	`"http":{"host":"logs.example.com","port":443,"user":"me","password":"SentinelLogPassword6",` +
	`"headers":[{"name":"X-Log-Auth","value":"SentinelLogHeader5"}]}}},` +
	`"liveness_probe":{"http":{"path":"/health","port":8080,` +
	`"headers":[{"name":"Authorization","value":"SentinelProbeHeader4"}]}},` +
	`"current_state":{"status":"running","description":""}}`

// redactAPI serves redactGroup as my-app (get, list, update) and answers a create with it; the PATCH and POST bodies
// it received are kept in bodies.
type redactAPI struct {
	mu     sync.Mutex
	bodies []string
}

func (a *redactAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch || r.Method == http.MethodPost {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("reading the request: %v", err)
			}
			a.mu.Lock()
			a.bodies = append(a.bodies, string(b))
			a.mu.Unlock()
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers") && r.Method == http.MethodGet:
			respond(t, w, `{"items":[`+redactGroup+`]}`)
		case strings.HasSuffix(r.URL.Path, "/containers") && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			respond(t, w, redactGroup)
		case strings.HasSuffix(r.URL.Path, "/containers/my-app"):
			respond(t, w, redactGroup)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (a *redactAPI) sent() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.bodies, "\n")
}

// redactRun is a run against a new redactAPI, with its stderr kept.
func redactRun(t *testing.T) (*testRun, *redactAPI, *bytes.Buffer) {
	t.Helper()
	api := &redactAPI{mu: sync.Mutex{}, bodies: nil}
	app := rejectionRun(t, api.server(t))
	var stderr bytes.Buffer
	app.Stderr = &stderr
	return app, api, &stderr
}

// TestRedactHidesEverySecret: with --redact, no secret value reaches stdout in json or yaml, from get, list, update
// or create; names, hosts and other values are still shown, the null variable stays null, and the marker is there.
func TestRedactHidesEverySecret(t *testing.T) {
	t.Parallel()
	lines := map[string][]string{
		"get":    {"container-groups", "get", "my-app"},
		"list":   {"container-groups", "list"},
		"update": {"container-groups", "update", "my-app", "--replicas", "1"},
		"create": {"container-groups", "create", "my-app", "--image", "docker.io/library/busybox:1.37"},
	}
	for name, args := range lines {
		for _, mode := range []string{"json", "yaml", "table"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkRedacted(t, append(slices.Clone(args), "--redact", "-o", mode), mode)
			})
		}
	}
}

// checkRedacted runs args against a redactAPI and checks that no secret reaches stdout or stderr, and, outside table
// mode, that the marker and the values that are not secret are on stdout.
func checkRedacted(t *testing.T, args []string, mode string) {
	t.Helper()
	app, _, stderr := redactRun(t)
	stdout, err := app.runRoot(t, args...)
	if err != nil {
		t.Fatalf("%v = %v\n%s", args, err, stderr)
	}
	for _, s := range redactSentinels() {
		if strings.Contains(stdout, s) || strings.Contains(stderr.String(), s) {
			t.Errorf("output holds %s:\n%s\n%s", s, stdout, stderr)
		}
	}
	if mode == "table" {
		return
	}
	for _, want := range []string{"REDACTED", "Authorization", "X-Log-Auth", "dotted.var", "api.axiom.co"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}

// TestRedactKeepsTheDocument: --redact changes values only. The json document has the same key paths with and
// without it, every secret becomes the marker, and the null variable stays null.
func TestRedactKeepsTheDocument(t *testing.T) {
	t.Parallel()
	app, _, _ := redactRun(t)
	plain := must(app.runRoot(t, "container-groups", "get", "my-app", "-o", "json"))(t)
	redacted := must(app.runRoot(t, "container-groups", "get", "my-app", "--redact", "-o", "json"))(t)
	var p, r any
	if err := json.Unmarshal([]byte(plain), &p); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(redacted), &r); err != nil {
		t.Fatal(err)
	}
	if got, want := docKeyPaths(r, ""), docKeyPaths(p, ""); !slices.Equal(got, want) {
		t.Errorf("key paths differ under --redact:\n got %v\nwant %v", got, want)
	}
	checkRedactedEnv(t, redacted)
	if plain == redacted || !strings.Contains(plain, "SentinelEnvRedact1") {
		t.Error("get without --redact must print the real values")
	}
}

// redactedGroupDoc is the part of a group document checkRedactedEnv reads.
type redactedGroupDoc struct {
	Container redactedContainer `json:"container"`
}

type redactedContainer struct {
	Env map[string]*string `json:"environment_variables"`
}

// checkRedactedEnv checks that every variable in the group document doc holds the marker, except the null one.
func checkRedactedEnv(t *testing.T, doc string) {
	t.Helper()
	var g redactedGroupDoc
	if err := json.Unmarshal([]byte(doc), &g); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"API_KEY", "name", "dotted.var"} {
		if got := g.Container.Env[k]; got == nil || *got != "REDACTED" {
			t.Errorf("environment_variables[%s] = %v, want REDACTED", k, got)
		}
	}
	if v, ok := g.Container.Env["UNSET"]; !ok || v != nil {
		t.Errorf("environment_variables[UNSET] = %v (present %t), want null", v, ok)
	}
}

// docKeyPaths is every object key path in v, sorted; list elements share their list's path.
func docKeyPaths(v any, path string) []string {
	var out []string
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			p := path + "." + k
			out = append(out, p)
			out = append(out, docKeyPaths(c, p)...)
		}
	case []any:
		for _, c := range t {
			out = append(out, docKeyPaths(c, path+"[]")...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestRedactNeverChangesTheRequest: --redact masks what is printed, never what is sent. A secret given with -e reaches
// the API whole, and stdout holds none of the group's secrets.
func TestRedactNeverChangesTheRequest(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"update": {"container-groups", "update", "my-app", "-e", "NEW=SentinelSentValue11"},
		"create": {"container-groups", "create", "my-app", "--image", "busybox", "-e", "NEW=SentinelSentValue11"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, api, stderr := redactRun(t)
			stdout, err := app.runRoot(t, append(args, "--redact", "-o", "json")...)
			if err != nil {
				t.Fatalf("%s = %v\n%s", name, err, stderr)
			}
			if !strings.Contains(api.sent(), `"NEW":"SentinelSentValue11"`) {
				t.Errorf("the request lacks the real value:\n%s", api.sent())
			}
			if strings.Contains(api.sent(), "REDACTED") {
				t.Errorf("the request holds the marker:\n%s", api.sent())
			}
			if strings.Contains(stdout, "SentinelEnvRedact1") {
				t.Errorf("stdout holds a secret:\n%s", stdout)
			}
		})
	}
}

// TestRedactWithWritableIsAUsageError: a redacted patch document would write the marker over every secret.
func TestRedactWithWritableIsAUsageError(t *testing.T) {
	t.Parallel()
	app, _, _ := redactRun(t)
	stdout, err := app.runRoot(t, "container-groups", "get", "my-app", "--writable", "--redact")
	var cerr *clierr.Error
	if !errors.As(err, &cerr) || cerr.Code != clierr.CodeUsage {
		t.Fatalf("err = %v, want exit 2", err)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
}

// TestRedactedValueWarns: a write whose secret field holds the marker warns, naming the field and never a value, and
// is sent as written.
func TestRedactedValueWarns(t *testing.T) {
	t.Parallel()
	patch := filepath.Join(t.TempDir(), "patch.json")
	doc := `{"container":{"environment_variables":{"API_KEY":"REDACTED","LEVEL":"debug"}}}`
	if err := os.WriteFile(patch, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	app, api, stderr := redactRun(t)
	// The fake keeps its group as it was, so the update's own check then fails; only the warning and the request are
	// under test.
	if _, err := app.runRoot(t, "container-groups", "update", "my-app", "-f", patch, "-o", "json"); err == nil {
		t.Fatal("update succeeded against a fake that applies nothing")
	}
	want := `warning: sending container.environment_variables.API_KEY as "REDACTED", the marker --redact prints in ` +
		"place of a secret; check that this is the value you want\n"
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr lacks the warning:\n%s", stderr)
	}
	if strings.Count(stderr.String(), "the marker --redact prints") != 1 {
		t.Errorf("want one marker warning:\n%s", stderr)
	}
	if !strings.Contains(api.sent(), `"API_KEY":"REDACTED"`) {
		t.Errorf("the patch was not sent as written:\n%s", api.sent())
	}
}

func TestCollectRedactedValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "an environment variable",
			body: `{"container":{"environment_variables":{"A":"REDACTED","B":"x","C":null}}}`,
			want: []string{"container.environment_variables.A"},
		},
		{
			name: "a header names its header",
			body: `{"liveness_probe":{"http":{"headers":[{"name":"Authorization","value":"REDACTED"}]}}}`,
			want: []string{"liveness_probe.http.headers[name=Authorization].value"},
		},
		{
			name: "a credential field",
			body: `{"container":{"logging":{"splunk":{"host":"h","token":"REDACTED"}}}}`,
			want: []string{"container.logging.splunk.token"},
		},
		{
			name: "the marker outside a secret field is no secret",
			body: `{"display_name":"REDACTED","container":{"image":"REDACTED","command":["REDACTED"]}}`,
			want: nil,
		},
		{
			name: "a header's name is no secret",
			body: `{"liveness_probe":{"http":{"headers":[{"name":"REDACTED","value":"v"}]}}}`,
			want: nil,
		},
		{name: "not JSON", body: `{`, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var doc any
			if json.Unmarshal([]byte(tt.body), &doc) != nil {
				doc = nil // a body that is not JSON finds nothing
			}
			var got []string
			collectRedactedValues(doc, "", "", "", &got)
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
