package ops

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ar4mirez/berth/internal/placement"
)

const (
	schemaDir = "../../docs/schemas"
	goldenDir = "../../test/parity/testdata/json"
	jsonDoc   = "../../docs/json.md"
)

func decode(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestSchemasAreCurrent: docs/schemas has exactly one file per document, and each is what its Go
// type generates now. BERTH_UPDATE_GOLDEN=1 rewrites them after an intended change: a field that
// was added keeps the version, and one that was removed or renamed needs a new one (docs/json.md).
func TestSchemasAreCurrent(t *testing.T) {
	update := os.Getenv("BERTH_UPDATE_GOLDEN") != ""
	want := map[string]bool{}
	for _, d := range Documents {
		file := SchemaFile(d.Name)
		if want[file] {
			t.Errorf("%s: two documents share %s", d.Name, file)
		}
		want[file] = true
		got, err := d.Schema()
		if err != nil {
			t.Error(err)
			continue
		}
		p := filepath.Join(schemaDir, file)
		if update {
			if err := os.MkdirAll(schemaDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		have, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("%s: %v (BERTH_UPDATE_GOLDEN=1 go test ./internal/ops writes it)", d.Name, err)
		} else if string(have) != string(got) {
			t.Errorf("%s is stale: %s's type changed (BERTH_UPDATE_GOLDEN=1 go test ./internal/ops rewrites it)", p, d.Name)
		}
	}
	files, err := os.ReadDir(schemaDir)
	if err != nil && !update {
		t.Fatal(err)
	}
	for _, f := range files {
		if !want[f.Name()] && strings.HasSuffix(f.Name(), ".json") {
			t.Errorf("%s/%s is no document's schema", schemaDir, f.Name())
		}
	}
}

// TestDocumentsValidate: every golden document (test/parity/testdata/json) validates against its
// schema, and so does a document of each kind that has no golden file.
func TestDocumentsValidate(t *testing.T) {
	schemas := map[string]map[string]any{}
	for _, d := range Documents {
		b, err := d.Schema()
		if err != nil {
			t.Fatal(err)
		}
		schemas[d.Name] = decode(t, b).(map[string]any)
	}
	check := func(what string, doc any) string {
		m, _ := doc.(map[string]any)
		name, _ := m["schema"].(string)
		s, ok := schemas[name]
		if !ok {
			t.Errorf("%s: schema %q isn't in ops.Documents", what, name)
			return ""
		}
		for _, p := range Validate(s, doc) {
			t.Errorf("%s (%s): %s", what, name, p)
		}
		return name
	}
	seen := map[string]bool{}
	files, err := os.ReadDir(goldenDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(goldenDir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		seen[check(f.Name(), decode(t, b))] = true
	}
	if len(files) < 15 {
		t.Fatalf("only %d golden documents in %s", len(files), goldenDir)
	}
	// The rest: built here, as the code builds them.
	g, _ := GetHostGuard(t.Context(), nil2{}, "box1")
	doc := fail(KindNotFound, "run: berth init acme", "unknown org 'acme'").Doc()
	var events []Event
	p := NewProgress(func(e Event) { events = append(events, e) }, "up", "acme")
	p.Step("image", "getting the image")
	_, _ = p.Writer("stdout").Write([]byte("line\n"))
	p.Done(fail(KindCommand, "", "docker exited with status 1"))
	pid, started, code := 41, "2026-11-27T18:00:00Z", 0
	proc := ProcessInfo{Name: "worker", State: "running", PID: &pid, StartedAt: &started, Restarts: 1, Argv: []string{"worker", "--once"}, EnvNames: []string{"API_URL"}}
	procDoc := Process{Schema: "berth.process/v1", Org: "acme", Name: "worker", State: "exited", StartedAt: &started, ExitCode: &code, Argv: proc.Argv, EnvNames: proc.EnvNames}
	started2 := true
	ask := Ask{ID: AskID("files.example.com"), Entry: "files.example.com", Kind: "name", Sources: []string{"refused"}, Ports: []int{443}, Count: 1,
		First: started, Last: started, Flags: []AskFlag{{Code: "uploads", Text: "takes data from anyone"}}, Question: "Let acme reach it?", Answers: AskAnswers}
	mount := Mount{Name: "agent", Source: "/run/agent/agent.sock", Target: "/run/berth-mounts/agent/agent.sock", Mode: "rw", Applied: true}
	samples := []any{g, Image{Schema: "berth.image/v1", Tag: "berth/claude-env:0123456789ab"}, doc,
		Mounts{Schema: "berth.mounts/v1", Org: "acme", Mounts: []Mount{mount}, Pending: false},
		Credentials{Schema: "berth.credentials/v1", Org: "acme", Mode: CredentialsMediated, Pending: true, Withheld: []string{"GH_TOKEN"}},
		Inspect{Schema: "berth.inspect/v1", Org: "acme", State: "running", Inspected: true,
			Sources:     []InspectSource{{Name: InspectOrg, Status: StatusInspected}},
			Environment: []InspectVar{{Name: "GH_TOKEN", Source: InspectOrg, Kind: KindGitHubToken}},
			Mounts:      []InspectMount{{Kind: "bind", Target: "/workspace", Flags: []string{}}}},
		MountDoc{Schema: "berth.mount/v1", Org: "acme", Name: mount.Name, Source: mount.Source, Target: mount.Target, Mode: "rw"},
		CheckoutDoc{Schema: "berth.checkout/v1", Org: "acme", Prefix: "runner-1a2b3c-", Repo: "github.com/acme/app", Relay: "/usr/local/bin/runner", SocketDir: "/run/berth-mounts/runner"},
		Processes{Schema: "berth.processes/v1", Org: "acme", Processes: []ProcessInfo{proc}}, procDoc,
		PlacementKeys{Schema: "berth.placement-keys/v1", Keys: []placement.PublicKey{{ID: "0123456789abcdef", Alg: "Ed25519", PublicKey: "MCowBQYDK2VwAyEA", NotAfter: "2026-12-04T18:15:00Z"}}},
		Asks{Schema: "berth.firewall-asks/v1", Org: "acme", Recording: &started2, More: 1, Asks: []Ask{ask}},
		Egress{Schema: "berth.egress/v1", Org: "acme", State: EgressNarrowed, Supported: &started2, Live: &started, Hosts: []string{"example.com"},
			Narrowing: &FirewallNarrow{Holder: "run-1", Provider: "anthropic", Entries: []string{"example.com"}, Dropped: []string{"pypi.org"}, Applied: true}},
		OrgAsks{Schema: "berth.asks/v1", Orgs: []Asks{{Schema: "berth.firewall-asks/v1", Org: "acme", Asks: []Ask{}}}},
		Tools{Schema: "berth.tools/v1", Org: "acme", Tools: []PinnedTool{{Name: "gadget", Source: "github:acme/gadget", Version: "1.4.2", Installed: true}}}}
	for _, e := range events {
		samples = append(samples, e)
	}
	for _, s := range samples {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		seen[check(reflect.TypeOf(s).Name(), decode(t, b))] = true
	}
	for _, d := range Documents {
		if !seen[d.Name] {
			t.Errorf("%s: no document of this kind was validated (add a golden case in test/parity, or a sample here)", d.Name)
		}
	}

	// The validator itself: a schema it wrote refuses what doesn't fit.
	bad := decode(t, []byte(`{"schema":"berth.image/v2","tag":7,"extra":true}`))
	want := "$.schema: is berth.image/v2, not berth.image/v1\n$.tag: is integer, not string\n$: has \"extra\", which the schema doesn't"
	if got := strings.Join(Validate(schemas["berth.image/v1"], bad), "\n"); got != want {
		t.Errorf("validator:\n%s\nwant:\n%s", got, want)
	}
	if got := Validate(schemas["berth.default-org/v1"], decode(t, []byte(`{"schema":"berth.default-org/v1"}`))); len(got) != 1 || got[0] != `$: lacks "org"` {
		t.Errorf("validator, missing field: %v", got)
	}
	if got := Validate(schemas["berth.default-org/v1"], decode(t, []byte(`{"schema":"berth.default-org/v1","org":null}`))); len(got) != 0 {
		t.Errorf("validator, null for a pointer: %v", got)
	}
}

// nil2 is a System with no guard installed.
type nil2 struct{ System }

func (nil2) Silent(context.Context, ...string) bool { return false }

// TestEveryDocumentIsRegistered: a type in this package with a `schema` field is in Documents, and
// docs/json.md has a section for every document.
func TestEveryDocumentIsRegistered(t *testing.T) {
	registered := map[string]bool{}
	for _, d := range Documents {
		registered[reflect.TypeOf(d.Type).Name()] = true
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), src, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(node ast.Node) bool {
			ts, ok := node.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, fld := range st.Fields.List {
				if fld.Tag != nil && strings.Contains(fld.Tag.Value, `json:"schema"`) {
					n++
					if !registered[ts.Name.Name] {
						t.Errorf("%s has a schema field but isn't in ops.Documents", ts.Name.Name)
					}
				}
			}
			return true
		})
	}
	if n != len(Documents) {
		t.Errorf("%d types have a schema field, and Documents has %d", n, len(Documents))
	}
	md, err := os.ReadFile(jsonDoc)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range Documents {
		if !strings.Contains(string(md), "`"+d.Name+"`") {
			t.Errorf("docs/json.md has no section for %s", d.Name)
		}
		if !strings.Contains(string(md), "schemas/"+SchemaFile(d.Name)) {
			t.Errorf("docs/json.md doesn't link %s's schema (schemas/%s)", d.Name, SchemaFile(d.Name))
		}
	}
}
