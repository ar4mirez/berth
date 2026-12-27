package parity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ar4mirez/berth/internal/api"
	"github.com/ar4mirez/berth/internal/apiclient"
	"github.com/ar4mirez/berth/internal/ops"
)

// apiSession runs `berth serve` (with global flags) against the parity fixtures, on a socket of its
// own, and returns a client for it: the real binary, over HTTP, with the fake docker behind it.
func apiSession(t *testing.T, files map[string]File, rules []Rule, global ...string) (*apiclient.Client, string, func() Result) {
	t.Helper()
	return apiSessionArgs(t, files, rules, nil, global...)
}

// apiSessionArgs is apiSession with more arguments for serve.
func apiSessionArgs(t *testing.T, files map[string]File, rules []Rule, serve []string, global ...string) (*apiclient.Client, string, func() Result) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "berth-api-") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	tool := allCalls()
	command := tool.Command
	tool.Command = func(run string, args []string) []string {
		argv := command(run, nil)
		return append(append(append(argv, global...), "serve"), args...)
	}
	sess, err := env.Start(t.TempDir(), tool, Scenario{Args: append([]string{"--socket", sock}, serve...), Files: files, Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	errOut := &syncBuffer{}
	serveStderr = errOut
	sess.Cmd.Stderr = errOut
	if err := sess.Cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sess.Cmd.Process.Signal(os.Interrupt)
		_ = sess.Cmd.Wait()
	})
	c := apiclient.Unix(sock)
	for i := 0; ; i++ {
		if _, err := c.Info(context.Background()); err == nil {
			break
		} else if i > 100 {
			t.Fatalf("berth serve didn't start: %v\n%s", err, errOut.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	return c, sock, func() Result {
		t.Helper()
		r, err := sess.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
}

// syncBuffer is a server's stderr, read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// serveStderr is the last apiSession's stderr.
var serveStderr *syncBuffer

// raw is a request without the client: the status, and the body.
func raw(t *testing.T, c *apiclient.Client, method, path, body string, header ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, c.Base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func kindOf(err error) ops.Kind {
	var e *ops.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// Secrets the tests hand the API, to look for afterwards where they must not be.
const (
	secretValue = "sk-or-PARITY-SECRET-VALUE"
	secretToken = "sk-ant-oat01-PARITY-NEW-TOKEN-VALUE"
)

// TestBerthAPI: over the socket, every endpoint answers with its document; errors are documents
// with the right status; arguments that don't fit are refused; and the socket is its owner's only.
func TestBerthAPI(t *testing.T) {
	files := merge(jsonRepos, map[string]File{
		"state/backups": {Dir: true},
		"state/backups/acme-20261006-023000.tar.zst.age": {Content: "age-encryption.org/v1\n", Mode: 0o600},
		"home/.config/berth/backup.key":                  {Content: "# public key: age1parity\nAGE-SECRET-KEY-1PARITY\n", Mode: 0o600},
	})
	c, sock, snap := apiSession(t, files, append([]Rule{
		{Bin: "docker", Match: `^exec claude-acme test -e /workspace/widget$`, Exit: 1},
		{Bin: "docker", Match: `^exec claude-acme test -e /workspace/gadget$`, Exit: 1},
		// Before the rule below, which answers every other `image inspect`: org_inspect reads one.
		inspectRules[1],
		{Bin: "docker", Match: `^image inspect`, Exit: 0},
		// A backup to restore: what its archive holds, and no Tailscale to bind the restored org to.
		extractRule(extracted("t-restored", restoredEnv)),
		{Bin: "tailscale", Match: `^ip -4$`, Exit: 1},
		// Remote Control's supervisor tries again when asked: one more start in its log.
		{Bin: "docker", Match: `grep -ac "starting remote-control"`, Stdout: "3\n", Once: true},
		{Bin: "docker", Match: `grep -ac "starting remote-control"`, Stdout: "4\n"},
	}, mcpRules...))
	ctx := context.Background()

	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("the socket: %v %v", fi, err)
	}
	info, err := c.Info(ctx)
	if err != nil || info.Schema != "berth.api/v1" || info.ReadOnly || !info.Writes || !info.Restarts {
		t.Errorf("GET /v1: %+v %v", info, err)
	}
	if status, body := raw(t, c, "GET", "/v1/openapi.json", ""); status != 200 || body != string(api.OpenAPI()) {
		t.Errorf("GET /v1/openapi.json: %d, and it isn't the committed document", status)
	}

	// A socket of this user's own, in a directory of its own, for a socket mount (#216).
	_, msock := socketDir(t, "agent.sock")

	// Every endpoint, through the generated client. A route this table lacks fails the test.
	calls := map[string]func() (any, error){
		"mounts_list":    func() (any, error) { return c.MountsList(ctx, "acme") },
		"checkouts_list": func() (any, error) { return c.CheckoutsList(ctx, "acme") },
		"checkout_set": func() (any, error) {
			return c.CheckoutSet(ctx, "acme", "runner-1-", "acme/absent", relayProg, relaySockets)
		},
		"checkout_remove":  func() (any, error) { return c.CheckoutRemove(ctx, "acme", "runner-1-") },
		"org_inspect":      func() (any, error) { return c.OrgInspect(ctx, "acme") },
		"credentials_show": func() (any, error) { return c.CredentialsShow(ctx, "acme") },
		"credentials_set":  func() (any, error) { return c.CredentialsSet(ctx, "acme", "stored") },
		"mount_set": func() (any, error) {
			return c.MountSet(ctx, "acme", "agent", msock, "/run/berth-mounts/agent/agent.sock", "")
		},
		"mount_remove":   func() (any, error) { return c.MountRemove(ctx, "acme", "agent") },
		"processes_list": func() (any, error) { return c.ProcessesList(ctx, "acme") },
		"process_start": func() (any, error) {
			return c.ProcessStart(ctx, "acme", "worker", []string{"worker", "--once"}, "", map[string]string{"API_KEY": secretValue}, "", 0, false)
		},
		"process_show":      func() (any, error) { return c.ProcessShow(ctx, "acme", "worker") },
		"process_stop":      func() (any, error) { return c.ProcessStop(ctx, "acme", "worker") },
		"placement_keys":    func() (any, error) { return c.PlacementKeys(ctx) },
		"tools_list":        func() (any, error) { return c.ToolsList(ctx, "acme") },
		"tool_set":          func() (any, error) { return c.ToolSet(ctx, "acme", "gadget", "github:acme/gadget", "1.4.2") },
		"tool_remove":       func() (any, error) { return c.ToolRemove(ctx, "acme", "gadget") },
		"hosts_list":        func() (any, error) { return c.HostsList(ctx) },
		"orgs_list":         func() (any, error) { return c.OrgsList(ctx) },
		"org_accounts":      func() (any, error) { return c.OrgAccounts(ctx, []string{"acme"}) },
		"backups_list":      func() (any, error) { return c.BackupsList(ctx, "acme") },
		"schedule_status":   func() (any, error) { return c.ScheduleStatus(ctx) },
		"org_info":          func() (any, error) { return c.OrgInfo(ctx, "acme") },
		"remote_status":     func() (any, error) { return c.RemoteStatus(ctx, "acme") },
		"org_logs":          func() (any, error) { return c.OrgLogs(ctx, "acme", 2) },
		"firewall_show":     func() (any, error) { return c.FirewallShow(ctx, "acme") },
		"firewall_presets":  func() (any, error) { return c.FirewallPresets(ctx, "acme") },
		"asks_all":          func() (any, error) { return c.AsksAll(ctx) },
		"firewall_asks":     func() (any, error) { return c.FirewallAsks(ctx, "acme", true) },
		"firewall_answer":   func() (any, error) { return c.FirewallAnswer(ctx, "acme", "000000000000", "deny") },
		"firewall_test":     func() (any, error) { return c.FirewallTest(ctx, "acme", []string{"pypi.org"}) },
		"repos_list":        func() (any, error) { return c.ReposList(ctx, "acme") },
		"env_list":          func() (any, error) { return c.EnvList(ctx, "acme") },
		"packages_list":     func() (any, error) { return c.PackagesList(ctx, "acme") },
		"firewall_allow":    func() (any, error) { return c.FirewallAllow(ctx, "acme", []string{"files.example.com"}) },
		"firewall_deny":     func() (any, error) { return c.FirewallDeny(ctx, "acme", []string{"pypi.org"}) },
		"firewall_narrow":   func() (any, error) { return c.FirewallNarrow(ctx, "acme", []string{"pypi.org"}) },
		"firewall_unnarrow": func() (any, error) { return c.FirewallUnnarrow(ctx, "acme") },
		"egress_show":       func() (any, error) { return c.EgressShow(ctx, "acme") },
		"egress_hold":       func() (any, error) { return c.EgressHold(ctx, "acme", "run-1", []string{"pypi.org"}) },
		"egress_lift":       func() (any, error) { return c.EgressLift(ctx, "acme", "run-2") },
		"repo_add":          func() (any, error) { return c.RepoAdd(ctx, "acme", "acme/widget", "", "", false) },
		"repo_remove":       func() (any, error) { return c.RepoRemove(ctx, "acme", "app") },
		"backup_create":     func() (any, error) { return c.BackupCreate(ctx, []string{"acme"}, false) },
		"org_restart":       func() (any, error) { return c.OrgRestart(ctx, "acme", "acme") },
		"org_up":            func() (any, error) { return c.OrgUp(ctx, "acme", "acme") },
		"org_down":          func() (any, error) { return c.OrgDown(ctx, "acme", "acme") },
		"org_create":        func() (any, error) { return c.OrgCreate(ctx, "t-new", "Ada Lovelace", "ada@example.com", "") },
		"org_destroy":       func() (any, error) { return c.OrgDestroy(ctx, "t-new", "t-new", false) },
		"firewall_on":       func() (any, error) { return c.FirewallOn(ctx, "acme") },
		"firewall_off":      func() (any, error) { return c.FirewallOff(ctx, "acme") },
		"firewall_reload":   func() (any, error) { return c.FirewallReload(ctx, "acme") },
		"repo_sync":         func() (any, error) { return c.RepoSync(ctx, "acme") },
		"package_presets":   func() (any, error) { return c.PackagePresets(ctx) },
		"packages_add":      func() (any, error) { return c.PackagesAdd(ctx, "acme", []string{"jq"}, true) },
		"packages_remove":   func() (any, error) { return c.PackagesRemove(ctx, "acme", []string{"jq"}, true) },
		"remote_restart":    func() (any, error) { return c.RemoteRestart(ctx, "acme", false) },
		"repo_audit":        func() (any, error) { return c.RepoAudit(ctx, "acme") },
		"repo_adopt":        func() (any, error) { return c.RepoAdopt(ctx, "acme", []string{"stray"}, false) },
		"repo_new":          func() (any, error) { return c.RepoNew(ctx, "acme", "gadget", true, "", "", false, "") },
		"repo_policy_set":   func() (any, error) { return c.RepoPolicySet(ctx, "acme", "warn", "acme") },
		"env_unset":         func() (any, error) { return c.EnvUnset(ctx, "acme", "NOPE_KEY", true, "acme") },
		"remote_logs":       func() (any, error) { return c.RemoteLogs(ctx, "acme") },
		"org_logout":        func() (any, error) { return c.OrgLogout(ctx, "acme", false, "acme") },
		"packages_build":    func() (any, error) { return c.PackagesBuild(ctx, "acme") },
		"schedule_on":       func() (any, error) { return c.ScheduleOn(ctx, "02:30", 7) },
		"schedule_off":      func() (any, error) { return c.ScheduleOff(ctx) },
		"schedule_run":      func() (any, error) { return c.ScheduleRun(ctx) },
		"image_pull":        func() (any, error) { return c.ImagePull(ctx) },
		"host_add": func() (any, error) {
			return c.HostAdd(ctx, "Bad Name", "ops@t-box.example", "", nil, "", false, "", "", false, "", "")
		},
		"host_remove":        func() (any, error) { return c.HostRemove(ctx, "t-box", false) },
		"host_rotate_access": func() (any, error) { return c.HostRotateAccess(ctx, "t-box") },
		"host_guard_status":  func() (any, error) { return c.HostGuardStatus(ctx, "t-box") },
		"host_guard_on":      func() (any, error) { return c.HostGuardOn(ctx, "t-box") },
		"host_guard_off":     func() (any, error) { return c.HostGuardOff(ctx, "t-box") },
		"org_rehydrate":      func() (any, error) { return c.OrgRehydrate(ctx, "acme") },
		"org_run":            func() (any, error) { return c.OrgRun(ctx, "acme", "say hello") },
		"repo_publish":       func() (any, error) { return c.RepoPublish(ctx, "acme", "gadget", "acme/gadget", "public") },
		"env_migrate":        func() (any, error) { return c.EnvMigrate(ctx, "acme", true) },
		"image_build":        func() (any, error) { return c.ImageBuild(ctx) },
		"berth_upgrade":      func() (any, error) { return c.BerthUpgrade(ctx, "", true) },
		"backup_restore": func() (any, error) {
			return c.BackupRestore(ctx, "acme-20261006-023000.tar.zst.age", "t-back", false, true, true, "acme-20261006-023000.tar.zst.age")
		},
		"org_migrate": func() (any, error) { return c.OrgMigrate(ctx, "acme", "local", "", false, "acme") },
		// What takes a secret (#167, phase 3).
		"env_set":          func() (any, error) { return c.EnvSet(ctx, "acme", "OPENROUTER_API_KEY", secretValue, true, "acme") },
		"env_pending":      func() (any, error) { return c.EnvPending(ctx, "acme") },
		"env_accept":       func() (any, error) { return c.EnvAccept(ctx, "acme", nil, true, "acme") },
		"token_set":        func() (any, error) { return c.TokenSet(ctx, "acme", secretToken, true, "acme") },
		"password_rotate":  func() (any, error) { return c.PasswordRotate(ctx, "acme", "acme") },
		"password_show":    func() (any, error) { return c.PasswordShow(ctx, "acme") },
		"backup_keygen":    func() (any, error) { return c.BackupKeygen(ctx) },
		"api_tokens_list":  func() (any, error) { return c.ApiTokensList(ctx) },
		"api_token_add":    func() (any, error) { return c.ApiTokenAdd(ctx, "t-phone", "write") },
		"api_token_remove": func() (any, error) { return c.ApiTokenRemove(ctx, "t-phone") },
	}
	want := map[string][]string{
		"hosts_list": {`"schema":"berth.hosts/v1"`}, "orgs_list": {`"schema":"berth.orgs/v1"`, `"name":"acme"`, `"name":"globex"`},
		"org_accounts": {`"github":"octo-acme"`}, "backups_list": {`"file":"acme-20261006-023000.tar.zst.age"`, `"encryption":"age"`},
		"schedule_status": {`"kind":"none"`}, "org_info": {`"schema":"berth.info/v1"`, `"state":"running"`},
		"remote_status": {`"state":"on"`}, "org_logs": {`claude-env[acme]: ready`}, "firewall_show": {`"live":"on (12 entries)"`},
		"firewall_presets": {`"name":"@python"`}, "firewall_test": {`"allowed":true`}, "repos_list": {`"dir":"app"`},
		"env_list": {`"schema":"berth.env/v1"`}, "packages_list": {`"schema":"berth.packages/v1"`},
		"mounts_list":      {`"schema":"berth.mounts/v1"`, `"mounts":[]`},
		"checkouts_list":   {`"schema":"berth.checkouts/v1"`, `"checkouts":[]`},
		"org_inspect":      {`"schema":"berth.inspect/v1"`, `"inspected":true`, `"name":"API_KEY"`, `"source":"processes"`, `"kind":"other"`},
		"mount_set":        {`"schema":"berth.mount/v1"`, `"name":"agent"`, `"target":"/run/berth-mounts/agent/agent.sock"`, `"mode":"rw"`, `"applied":false`},
		"mount_remove":     {`"schema":"berth.mounts/v1"`, `"mounts":[]`},
		"credentials_show": {`"schema":"berth.credentials/v1"`, `"mode":"stored"`},
		"credentials_set":  {`"schema":"berth.credentials/v1"`, `"mode":"stored"`},
		"processes_list":   {`"schema":"berth.processes/v1"`, `"name":"worker"`},
		"process_start":    {`"schema":"berth.process/v1"`, `"org":"acme"`, `"state":"running"`, `"env_names":["API_KEY"]`},
		"process_show":     {`"schema":"berth.process/v1"`, `"pid":41`},
		"process_stop":     {`"schema":"berth.process/v1"`, `"state":"exited"`},
		"placement_keys":   {`"schema":"berth.placement-keys/v1"`, `"alg":"Ed25519"`, `"not_after":`},
		"tools_list":       {`"schema":"berth.tools/v1"`, `"tools":[]`},
		"tool_set":         {`"schema":"berth.tools/v1"`, `"name":"gadget"`, `"source":"github:acme/gadget"`, `"version":"1.4.2"`, `"installed":false`},
		"tool_remove":      {`"schema":"berth.tools/v1"`, `"tools":[]`},
		"firewall_allow":   {`allowed: files.example.com`, `"files.example.com"`}, "firewall_deny": {`removed: pypi.org`},
		"egress_show": {`"schema":"berth.egress/v1"`, `"hosts":["pypi.org"]`}, "egress_hold": {`"state":"narrowed"`, `"holder":"run-1"`, `"applied":true`},
		"egress_lift":       {`"holder":"run-1"`}, // run-2 doesn't hold it: nothing changes
		"firewall_unnarrow": {`"schema":"berth.firewall/v1"`, `"narrow":null`},
		"repo_add":          {`Registered github.com/acme/widget as /workspace/widget`}, "repo_remove": {`Unregistered /workspace/app`},
		"backup_create": {`Wrote `}, "org_restart": {`"org":"acme"`}, "org_up": {`"org":"acme"`}, "org_down": {`"org":"acme"`},
		"org_create": {`Created `, `berth up t-new`}, "org_destroy": {`This permanently removes t-new`, `Destroyed t-new.`},
		"firewall_on": {`"mode on"`}, "firewall_off": {`"mode off"`}, "firewall_reload": {`"schema":"berth.firewall/v1"`},
		"repo_sync": {`Cloned widget`}, "package_presets": {`"name":"@playwright-chromium"`, `"libnss3"`},
		"packages_add": {`added: jq`, `"entries":["jq"]`}, "packages_remove": {`removed: jq`, `"entries":[]`},
		"remote_restart": {`Restarting; back in ~5s.`},
		"repo_audit":     {`"schema":"berth.repo-audit/v1"`, `"stray"`}, "repo_adopt": {`skip stray: not a git repo`},
		"repo_new": {`Created local repo`}, "repo_policy_set": {`REPO_POLICY=warn`, `Restarted claude-acme to apply it.`},
		"remote_logs": {`"lines":[`}, "org_logout": {`Logged out acme`}, "packages_build": {`has no extra packages`},
		"schedule_on": {`daily at 02:30, keeping the newest 7 backups per org`}, "schedule_off": {`Backup schedule removed.`},
		"org_rehydrate": {`== Rehydrating acme`}, "org_run": {`"org":"acme"`}, "image_build": {`"output"`},
		"env_migrate":    {`Moved CLAUDE_CODE_OAUTH_TOKEN to `, `Nothing was restarted`},
		"backup_restore": {`Restoring 't-restored' from old-host`, `as 't-back'`, `Start with: berth up t-back`},
		"env_set":        {`Set OPENROUTER_API_KEY for acme.`}, "env_pending": {`"names":[]`}, "env_accept": {`Nothing is waiting in acme.`},
		"token_set": {`Token saved for acme.`}, "password_rotate": {`Rotated; the browser terminal restarts`},
		"api_tokens_list": {`"tokens":[]`}, "api_token_add": {`"name":"t-phone"`, `"scope":"write"`, `"token":"berth_`},
		"api_token_remove": {`Removed t-phone`},
	}
	// What these fixtures have nothing for: no such variable, no systemd, no released image. The
	// command's own refusal is the answer, as a document.
	refuses := map[string]string{
		"env_unset": "NOPE_KEY is not set for acme",
		// The fake container's status never says narrowed, as an image from before the list's
		// wouldn't: TestBerthFwNarrow has the rest.
		"firewall_narrow": "is NOT narrowed",
		// No checkout here: TestCheckoutsAPI registers and removes one.
		"checkout_set":    "isn't a registered repo of acme",
		"checkout_remove": "has no managed checkouts",
		"schedule_run":    "no systemd schedule to run",
		"image_pull":      "has no released image",
		// No registered host here, and no upgrade to go back from: test/integration has the hosts.
		"host_add":           "invalid host name",
		"repo_publish":       "has no commits yet",
		"host_remove":        "unknown host 't-box'",
		"host_rotate_access": "unknown host 't-box'",
		"host_guard_status":  "unknown host 't-box'",
		"host_guard_on":      "unknown host 't-box'",
		"host_guard_off":     "unknown host 't-box'",
		"berth_upgrade":      "no previous version recorded",
		// Moving an org needs another host: the command says where it already is.
		"org_migrate": "acme is already on local",
		// This machine has its backup key already.
		"backup_keygen": "already exists (public key:",
		// Nothing was refused or asked for here: TestBerthAsks answers one.
		"firewall_answer": "no open ask",
	}
	var answers []string // every endpoint's answer, to look for what must never be in one
	var shown string     // password_show's answer
	for _, r := range api.Routes {
		call, ok := calls[r.Tool]
		if !ok {
			t.Errorf("%s %s (%s): this test doesn't call it", r.Method, r.Path, r.Tool)
			continue
		}
		out, err := call()
		if why, ok := refuses[r.Tool]; ok {
			// The endpoint reached its command, which said why it won't here.
			if err == nil || !strings.Contains(err.Error(), why) {
				t.Errorf("%s %s: %v, want the command's own %q", r.Method, r.Path, err, why)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s %s: %q", r.Method, r.Path, err.Error())
			continue
		}
		got := asJSON(out)
		if r.Tool == "password_show" {
			shown = got // the one answer that holds a secret, on purpose: checked on its own below
			continue
		}
		answers = append(answers, got)
		for _, w := range want[r.Tool] {
			if !strings.Contains(got, w) {
				t.Errorf("%s %s: no %s in %s", r.Method, r.Path, w, got)
			}
		}
		if strings.Contains(got, "sk-ant-") || strings.Contains(got, "PARITY-TOKEN") || strings.Contains(got, "AGE-SECRET") {
			t.Errorf("%s %s returned a secret: %s", r.Method, r.Path, got)
		}
	}
	res := snap()
	// A secret handed to the API is stored where its command stores it, and is nowhere else: not in
	// an answer, not in the audit log, not in what the server printed, not in an operation's events.
	tree := asJSON(res.Tree)
	audit0 := strings.Join(auditLines(t, res), "\n")
	password := ""
	if _, quoted, ok := strings.Cut(treeLine(res, "state/orgs/acme/config/secrets/ttyd_credential"), " 0600 "); ok {
		if content, err := strconv.Unquote(quoted); err == nil {
			_, password, _ = strings.Cut(strings.TrimSpace(content), ":")
		}
	}
	if len(password) < 16 {
		t.Errorf("password_rotate left no password in the org's secrets: %q", treeLine(res, "state/orgs/acme/config/secrets/ttyd_credential"))
	}
	var minted string
	for _, a := range answers {
		if _, rest, ok := strings.Cut(a, `"token":"berth_`); ok {
			minted, _, _ = strings.Cut("berth_"+rest, `"`)
		}
	}
	for what, secret := range map[string]string{"a variable's value": secretValue, "a Claude token": secretToken, "the rotated password": password} {
		if secret == "" {
			continue
		}
		if !strings.Contains(tree, secret) {
			t.Errorf("%s isn't stored anywhere in the state root", what)
		}
		for where, text := range map[string]string{"an answer": strings.Join(answers, "\n"), "the audit log": audit0, "the server's output": serveStderr.String()} {
			if strings.Contains(text, secret) {
				t.Errorf("%s is in %s", what, where)
			}
		}
	}
	// The password is shown to the one endpoint that is asked for it, and that asking is recorded:
	// the org, never the password.
	if !strings.Contains(shown, `"user":"node"`) || password == "" || !strings.Contains(shown, `"password":"`+password+`"`) {
		t.Errorf("password_show: %s, want the user and the password in the org's secrets", shown)
	}
	if !strings.Contains(audit0, `password_show|ok|{"org":"acme"}`) {
		t.Errorf("the audit log doesn't have that the password was shown:\n%s", audit0)
	}
	if minted == "" || strings.Contains(audit0, minted) || strings.Contains(serveStderr.String(), minted) || strings.Contains(tree, minted) {
		t.Errorf("the API token made (%q) is in the audit log, the server's output or a file: only its hash is kept", minted)
	}
	// With progress asked for as events, too: what the command prints isn't streamed.
	for _, tc := range []struct{ method, path, body, secret string }{
		{"PUT", "/v1/orgs/acme/env/SENTRY_DSN", `{"value":"` + secretValue + `-2","no_restart":true,"confirm":"acme"}`, secretValue},
		{"PUT", "/v1/orgs/acme/token", `{"token":"` + secretToken + `-2","no_restart":true,"confirm":"acme"}`, secretToken},
	} {
		status, body := raw(t, c, tc.method, tc.path, tc.body, "Accept", "text/event-stream")
		if status != 200 || !strings.Contains(body, "event: result") || strings.Contains(body, tc.secret) {
			t.Errorf("%s %s as events: %d %s", tc.method, tc.path, status, body)
		}
	}
	if status, body := raw(t, c, "POST", "/v1/orgs/acme/password/rotate", `{"confirm":"acme"}`, "Accept", "text/event-stream"); status != 200 || strings.Contains(body, "pass:") {
		t.Errorf("password rotate as events: %d %s", status, body)
	}
	// What can't be read whole is refused, and a secret is never echoed in a refusal.
	for _, body := range []string{`{"value":"two\nlines","confirm":"acme"}`, `{"value":"","confirm":"acme"}`, `{"value":"it's-` + secretValue + `","no_restart":true,"confirm":"acme"}`} {
		if status, answer := raw(t, c, "PUT", "/v1/orgs/acme/env/T_KEY", body); status < 400 || strings.Contains(answer, secretValue) {
			t.Errorf("env set %s: %d %s", body, status, answer)
		}
	}
	if status, answer := raw(t, c, "PUT", "/v1/orgs/acme/token", `{"token":"not-a-token-`+secretValue+`","confirm":"acme"}`); status < 400 || strings.Contains(answer, secretValue) {
		t.Errorf("a token that isn't one: %d %s", status, answer)
	}
	res = snap()
	if !hasCall(res, `"claude" "-p" "say hello"`) {
		t.Errorf("org_run ran no claude -p with the prompt:\n%s", strings.Join(res.Calls, "\n"))
	}
	if strings.Contains(strings.Join(auditLines(t, res), "\n"), "say hello") {
		t.Error("the audit log has a prompt: it is the user's words, and may hold anything")
	}
	// A process's variables reach the container on stdin: never on a command line.
	if hasCall(res, secretValue) || !hasCall(res, `"-i" "claude-acme"`) {
		t.Errorf("process_start put a variable's value on a command line, or ran no berth-proc:\n%s", strings.Join(res.Calls, "\n"))
	}
	if !hasCall(res, `"up" "-d" "--force-recreate"`) || !hasCall(res, `"down"`) {
		t.Errorf("the lifecycle endpoints ran no compose:\n%s", strings.Join(res.Calls, "\n"))
	}
	audit := strings.Join(auditLines(t, res), "\n")
	for _, w := range []string{`firewall_allow|ok|{"entries":["files.example.com"],"org":"acme"}`, `repo_remove|ok|{"dir":"app","org":"acme"}`, `org_restart|ok|{"org":"acme"}`, `backup_create|ok|`,
		`org_create|ok|{"email":"ada@example.com","name":"Ada Lovelace","org":"t-new"}`, `org_destroy|ok|{"keep_backups":false,"org":"t-new"}`, `firewall_off|ok|{"org":"acme"}`,
		`packages_add|ok|{"entries":["jq"],"no_build":true,"org":"acme"}`, `remote_restart|ok|{"fresh":false,"org":"acme"}`, `repo_sync|ok|{"org":"acme"}`,
		`org_run|ok|{"org":"acme"}`, `host_remove|failed|{"force":false,"host":"t-box"}`, `env_migrate|ok|{"no_backup":true,"org":"acme"}`,
		`mount_set|ok|{"mode":"","name":"agent","org":"acme","source":"` + msock + `","target":"/run/berth-mounts/agent/agent.sock"}`, `mount_remove|ok|{"name":"agent","org":"acme"}`,
		`process_start|ok|{"argv":["worker","--once"],"cwd":"","env_names":["API_KEY"],"name":"worker","org":"acme","placement":false,"restart":"","stop_grace_seconds":0}`, `process_stop|ok|{"name":"worker","org":"acme"}`,
		`tool_set|ok|{"name":"gadget","org":"acme","source":"github:acme/gadget","version":"1.4.2"}`, `tool_remove|ok|{"name":"gadget","org":"acme"}`} {
		if !strings.Contains(audit, w) {
			t.Errorf("the audit log lacks %s:\n%s", w, audit)
		}
	}
	if auditVia != "api" {
		t.Errorf("the audit log's via is %q", auditVia)
	}

	// Errors are documents, with the status of their kind.
	if _, err := c.OrgInfo(ctx, "nope"); kindOf(err) != ops.KindNotFound || !strings.Contains(err.Error(), "unknown org 'nope'") {
		t.Errorf("an unknown org: %v", err)
	}
	if _, err := c.RemoteStatus(ctx, "globex"); kindOf(err) != ops.KindNotRunning {
		t.Errorf("an org that is down: %v (%s)", err, kindOf(err))
	}
	// An org that has never started (no quarantine folder yet) has its repos listed: `repo ls` ends
	// with ccenv's exit 2 there, and a list has nothing to refuse.
	if r, err := c.ReposList(ctx, "globex"); err != nil || r.Org != "globex" || len(r.Quarantined) != 0 {
		t.Errorf("the repos of an org that never started: %+v, %v", r, err)
	}
	for _, tc := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"GET", "/v1/orgs/nope", "", 404, `"kind": "not-found"`},
		{"GET", "/v1/orgs/globex/remote", "", 409, `"kind": "not-running"`},
		{"GET", "/v1/nothing", "", 404, "no GET /v1/nothing in this API"},
		{"PUT", "/v1/orgs", "", 404, "no PUT /v1/orgs in this API"},
		{"GET", "/v1/orgs/acme/logs?lines=many", "", 400, "lines must be a number"},
		{"GET", "/v1/orgs/acme/logs?follow=1", "", 400, `no query parameter \"follow\"`},
		{"POST", "/v1/orgs/acme/firewall/allow", `{"entries":["x.example"],"org":"globex"}`, 400, "org is in the path"},
		{"POST", "/v1/orgs/acme/firewall/allow", `{"entries":["x.example"],"force":true}`, 400, "don't fit firewall_allow"},
		{"POST", "/v1/orgs/acme/firewall/allow", `not json`, 400, "isn't a JSON object"},
		{"POST", "/v1/orgs/acme/firewall/allow", `{"entries":["web-git-*.example.app"]}`, 500, "berth.error/v1"},
		{"POST", "/v1/orgs/acme/repos", `{"repo":"--no-clone"}`, 500, "can't start with '-'"},
		// A backup is named, never a path on the server; and restoring one is confirmed with its name.
		{"POST", "/v1/backups/restore", `{"file":"../../etc/passwd","confirm":"../../etc/passwd"}`, 500, "not a path"},
		{"POST", "/v1/backups/restore", `{"file":"/tmp/x.tar.zst","confirm":"/tmp/x.tar.zst"}`, 500, "not a path"},
		{"POST", "/v1/backups/restore", `{"file":"nope-20260101-000000.tar.zst","confirm":"nope-20260101-000000.tar.zst"}`, 404, "no backup named"},
		{"POST", "/v1/backups/restore", `{"file":"acme-20261006-023000.tar.zst.age"}`, 403, "confirm set to"},
		{"POST", "/v1/backups/restore", `{"file":"acme-20261006-023000.tar.zst.age","confirm":"acme"}`, 403, "confirm set to"},
		{"POST", "/v1/orgs/acme/migrate", `{"host":"local"}`, 403, "confirm set to"},
		{"POST", "/v1/orgs/acme/migrate", `{"host":"ops@elsewhere.example","confirm":"acme"}`, 404, "unknown host"},
	} {
		status, body := raw(t, c, tc.method, tc.path, tc.body)
		if status != tc.status || !strings.Contains(body, tc.want) || !strings.Contains(body, "berth.error/v1") {
			t.Errorf("%s %s %s: %d %s (want %d, %q)", tc.method, tc.path, tc.body, status, body, tc.status, tc.want)
		}
	}
	// A second server on the same socket is refused, and so is a path that isn't a socket.
	out := run(t, Berth(berthBin), Scenario{Args: []string{"serve", "--socket", sock}, Files: twoOrgs})
	if out.Exit != 1 || !strings.Contains(out.Stderr, "already listening") {
		t.Errorf("a second server: exit %d, %q", out.Exit, out.Stderr)
	}
	plain := filepath.Join(filepath.Dir(sock), "file")
	if err := os.WriteFile(plain, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = run(t, Berth(berthBin), Scenario{Args: []string{"serve", "--socket", plain}, Files: twoOrgs})
	if b, _ := os.ReadFile(plain); out.Exit != 1 || !strings.Contains(out.Stderr, "isn't a socket") || string(b) != "mine" {
		t.Errorf("a file in the socket's place: exit %d, %q, the file is %q", out.Exit, out.Stderr, b)
	}
}

// TestBerthAPISafety: a restart endpoint refuses without the org's name as confirm, and runs
// nothing; with --read-only every write is refused; progress streams as events.
func TestBerthAPISafety(t *testing.T) {
	ctx := context.Background()
	c, _, snap := apiSession(t, twoOrgs, mcpRules)
	for name, call := range map[string]func(string) error{
		"restart": func(confirm string) error { _, err := c.OrgRestart(ctx, "acme", confirm); return err },
		"up":      func(confirm string) error { _, err := c.OrgUp(ctx, "acme", confirm); return err },
		"down":    func(confirm string) error { _, err := c.OrgDown(ctx, "acme", confirm); return err },
	} {
		for _, confirm := range []string{"", "yes", "globex", "ACME"} {
			if err := call(confirm); kindOf(err) != ops.KindRefused || !strings.Contains(err.Error(), "stops the work running in acme") {
				t.Errorf("%s with confirm %q: %v", name, confirm, err)
			}
		}
	}
	if status, body := raw(t, c, "POST", "/v1/orgs/acme/restart", ""); status != 403 || !strings.Contains(body, `confirm set to \"acme\"`) {
		t.Errorf("POST restart with no body: %d %s", status, body)
	}
	res := snap()
	if hasCall(res, `"compose"`) {
		t.Errorf("an unconfirmed restart ran compose:\n%s", strings.Join(res.Calls, "\n"))
	}
	if got := auditLines(t, res); len(got) != 13 || !strings.Contains(got[0], "|refused|") {
		t.Errorf("the refused restarts in the audit log: %v", got)
	}
	// Confirmed, and asked for as a stream: its progress, then the result.
	var events []string
	err := c.Stream(ctx, "POST", "/v1/orgs/acme/restart", map[string]any{"confirm": "acme"}, func(event string, data json.RawMessage) {
		events = append(events, event)
		if event == "start" && !strings.Contains(string(data), `"op":"restart"`) {
			t.Errorf("the start event: %s", data)
		}
	})
	if err != nil || len(events) < 3 || events[0] != "start" || events[len(events)-2] != "done" || events[len(events)-1] != "result" {
		t.Errorf("a streamed restart: %v, events %v", err, events)
	}
	// A stream that is refused ends with the error.
	if err := c.Stream(ctx, "POST", "/v1/orgs/acme/restart", nil, nil); kindOf(err) != ops.KindRefused {
		t.Errorf("a refused stream: %v", err)
	}

	// --read-only: reads answer; no write runs, confirmed or not.
	c, _, snap = apiSession(t, twoOrgs, mcpRules, "--read-only")
	if info, err := c.Info(ctx); err != nil || !info.ReadOnly || info.Writes || info.Restarts {
		t.Errorf("--read-only, GET /v1: %+v %v", info, err)
	}
	if o, err := c.OrgsList(ctx); err != nil || len(o.Orgs) != 2 {
		t.Errorf("--read-only, orgs: %v %v", o, err)
	}
	for name, err := range map[string]error{
		"firewall_allow": func() error { _, err := c.FirewallAllow(ctx, "acme", []string{"x.example"}); return err }(),
		"repo_add":       func() error { _, err := c.RepoAdd(ctx, "acme", "acme/widget", "", "", false); return err }(),
		"backup_create":  func() error { _, err := c.BackupCreate(ctx, []string{"acme"}, false); return err }(),
		"org_restart":    func() error { _, err := c.OrgRestart(ctx, "acme", "acme"); return err }(),
		"org_down":       func() error { _, err := c.OrgDown(ctx, "acme", "acme"); return err }(),
	} {
		if kindOf(err) != ops.KindRefused {
			t.Errorf("--read-only, %s: %v", name, err)
		}
	}
	res = snap()
	if hasCall(res, `"compose"`) || hasCall(res, "archive") || treeLine(res, "state/audit.log") != "" ||
		strings.Contains(treeLine(res, "state/orgs/acme/config/firewall.txt"), "x.example") {
		t.Errorf("--read-only: something ran or was written:\n%s", strings.Join(res.Calls, "\n"))
	}
}

// tokenFile is three tokens as `serve token add` stores them: their hashes.
func tokenFile(tokens map[string]string) string {
	var list []map[string]string
	for _, scope := range []string{"read", "write", "restart", "admin"} {
		if tokens[scope] == "" {
			continue
		}
		sum := sha256.Sum256([]byte(tokens[scope]))
		list = append(list, map[string]string{"name": "t-" + scope, "scope": scope, "sha256": hex.EncodeToString(sum[:]), "created": "2026-10-07T00:00:00Z"})
	}
	b, _ := json.Marshal(map[string]any{"schema": "berth.api-tokens/v1", "tokens": list})
	return string(b)
}

// TestBerthAPIOverTCP: on TCP the API is TLS only; a request with no token, or a wrong one, is
// refused; a token does what its scope allows and no more.
func TestBerthAPIOverTCP(t *testing.T) {
	ctx := context.Background()
	tokens := map[string]string{"read": "berth_READ-fixture-token", "write": "berth_WRITE-fixture-token", "restart": "berth_RESTART-fixture-token", "admin": "berth_ADMIN-fixture-token"}
	files := merge(twoOrgs, map[string]File{"home/.config/berth/api/tokens.json": {Content: tokenFile(tokens), Mode: 0o600}})
	c, _, snap := apiSessionArgs(t, files, mcpRules, []string{"--listen", "127.0.0.1:0"})
	var addr, print string
	for i := 0; i < 100 && addr == ""; i++ {
		if m := regexp.MustCompile(`https://(127\.0\.0\.1:\d+) \(TLS, tokens; certificate sha256 ([0-9a-f]{64})\)`).FindStringSubmatch(serveStderr.String()); m != nil {
			addr, print = m[1], m[2]
		}
		time.Sleep(20 * time.Millisecond)
	}
	if addr == "" {
		t.Fatalf("no TCP address in: %s", serveStderr.String())
	}
	as := func(token string) *apiclient.Client { return apiclient.TCP(addr, token, print) }

	// No token, a wrong one, and one that isn't a bearer token: 401, for a read too.
	for _, header := range [][]string{nil, {"Authorization", "Bearer berth_nope"}, {"Authorization", "Bearer "}, {"Authorization", "Basic " + tokens["restart"]}, {"Authorization", tokens["restart"]}} {
		status, body := raw(t, as(""), "GET", "/v1/orgs", "", header...)
		if status != 401 || !strings.Contains(body, "needs a token") || strings.Contains(body, "acme") {
			t.Errorf("%v: %d %s", header, status, body)
		}
	}
	if status, _ := raw(t, as(""), "POST", "/v1/orgs/acme/restart", `{"confirm":"acme"}`); status != 401 {
		t.Errorf("a restart with no token: %d", status)
	}
	// Not TLS: no answer from the API at all.
	if resp, err := http.Get("http://" + addr + "/v1/orgs"); err == nil {
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == 200 || strings.Contains(string(b), "acme") {
			t.Errorf("plain HTTP was served: %d %s", resp.StatusCode, b)
		}
	}
	// A certificate that isn't the pinned one is refused by the client.
	if _, err := apiclient.TCP(addr, tokens["read"], strings.Repeat("0", 64)).OrgsList(ctx); err == nil || !strings.Contains(err.Error(), "isn't the pinned one") {
		t.Errorf("a wrong pin: %v", err)
	}

	// Scopes.
	// In this order: the admin answers what the write token asked for.
	for _, c := range []struct {
		scope string
		may   [4]bool
	}{{"read", [4]bool{true}}, {"write", [4]bool{true, true}}, {"restart", [4]bool{true, true, true}}, {"admin", [4]bool{true, true, true, true}}} {
		scope, may := c.scope, c.may
		cl := as(tokens[scope])
		info, err := cl.Info(ctx)
		if err != nil || info.Writes != may[1] || info.Restarts != may[2] || info.Admin != may[3] {
			t.Errorf("%s: GET /v1: %+v %v", scope, info, err)
		}
		if o, err := cl.OrgsList(ctx); err != nil || len(o.Orgs) < 1 || o.Orgs[0].Name != "acme" {
			t.Errorf("%s: orgs: %v", scope, err)
		}
		// Widening is the owner's (the admin scope): a token that may only write asks instead.
		_, err = cl.FirewallAllow(ctx, "acme", []string{scope + ".example"})
		if (err == nil) != may[3] || (err != nil && kindOf(err) != ops.KindRefused) || (may[1] && !may[3]) != (err != nil && strings.Contains(err.Error(), "the owner is asked")) {
			t.Errorf("%s: firewall allow: %v", scope, err)
		}
		if _, err = cl.FirewallOff(ctx, "acme"); (err == nil) != may[3] || (may[1] && !may[3]) != (err != nil && strings.Contains(err.Error(), "the owner is asked")) {
			t.Errorf("%s: firewall off: %v", scope, err)
		}
		if may[3] {
			if _, err = cl.FirewallOn(ctx, "acme"); err != nil {
				t.Errorf("%s: firewall on: %v", scope, err)
			}
		}
		// Every token sees the asks; only the admin scope answers one.
		asks, err := cl.FirewallAsks(ctx, "acme", true)
		if err != nil {
			t.Errorf("%s: asks: %v", scope, err)
		}
		if _, err := cl.FirewallAnswer(ctx, "acme", ops.AskID("write.example"), "always"); may[3] == (err != nil && strings.Contains(err.Error(), "admin scope")) {
			t.Errorf("%s: answer: %v (asks %+v)", scope, err, asks.Asks)
		}
		_, err = cl.OrgRestart(ctx, "acme", "acme")
		if (err == nil) != may[2] || (err != nil && kindOf(err) != ops.KindRefused) {
			t.Errorf("%s: restart: %v", scope, err)
		}
		// A narrow list is the caller's to choose, and clearing it widens: both are the admin's.
		if _, err := cl.FirewallNarrow(ctx, "acme", []string{"pypi.org"}); may[3] == (err != nil && strings.Contains(err.Error(), "admin scope")) {
			t.Errorf("%s: firewall narrow: %v", scope, err)
		}
		if _, err := cl.FirewallUnnarrow(ctx, "acme"); may[3] == (err != nil && strings.Contains(err.Error(), "admin scope")) ||
			(!may[3] && kindOf(err) != ops.KindRefused) {
			t.Errorf("%s: firewall unnarrow: %v", scope, err)
		}
		// A held narrowing is the write scope's: it can only take away. Anyone may see who holds it.
		_, err = cl.EgressHold(ctx, "acme", "run-1", []string{"pypi.org"})
		if (err == nil) != may[1] || (err != nil && kindOf(err) != ops.KindRefused) {
			t.Errorf("%s: egress hold: %v", scope, err)
		}
		if _, err := cl.EgressHold(ctx, "acme", "run-1", []string{"evil.example"}); err == nil || (may[1] && kindOf(err) != ops.KindUsage) {
			t.Errorf("%s: egress hold, outside the allowlist: %v", scope, err)
		}
		if e, err := cl.EgressShow(ctx, "acme"); err != nil || e.Narrowing == nil || (e.Narrowing.Holder == "run-1") != may[1] { // the fake container always says narrowed
			t.Errorf("%s: egress show: %+v %v", scope, e, err)
		}
		if e, err := cl.EgressLift(ctx, "acme", "run-2"); (err == nil) != may[1] || (err == nil && e.Narrowing == nil) {
			t.Errorf("%s: egress lift, by another holder: %+v %v", scope, e, err)
		}
		// What can't be undone needs the admin scope, and then the confirmation as well.
		if _, err := cl.OrgDestroy(ctx, "globex", "", false); kindOf(err) != ops.KindRefused || strings.Contains(err.Error(), "admin scope") == may[3] {
			t.Errorf("%s: destroy without confirm: %v", scope, err)
		}
		if _, err := cl.OrgDestroy(ctx, "globex", "globex", false); !may[3] && (kindOf(err) != ops.KindRefused || !strings.Contains(err.Error(), "admin scope")) {
			t.Errorf("%s: destroy: %v", scope, err)
		} else if may[3] && (err != nil) {
			t.Errorf("%s: destroy: %v", scope, err)
		}
		// So does being shown one: the browser terminal's password is for a caller that may do
		// everything, and nobody else, though showing it changes nothing.
		if _, err := cl.PasswordShow(ctx, "acme"); may[3] == (kindOf(err) == ops.KindRefused) ||
			(!may[3] && !strings.Contains(err.Error(), "admin scope")) {
			t.Errorf("%s: password show: %v", scope, err)
		}
		// Taking a secret needs the admin scope too, whatever else the token may do.
		if _, err := cl.EnvSet(ctx, "acme", "SCOPE_KEY", secretValue, true, "acme"); (err == nil) != may[3] ||
			(err != nil && (kindOf(err) != ops.KindRefused || !strings.Contains(err.Error(), "admin scope") || strings.Contains(err.Error(), secretValue))) {
			t.Errorf("%s: env set: %v", scope, err)
		}
		if _, err := cl.ApiTokenAdd(ctx, "t-"+scope+"-made", "admin"); (err == nil) != may[3] {
			t.Errorf("%s: making an admin token: %v", scope, err)
		}
		// Even the restart scope needs the confirmation.
		if _, err := cl.OrgRestart(ctx, "acme", ""); kindOf(err) != ops.KindRefused {
			t.Errorf("%s: restart without confirm: %v", scope, err)
		}
	}
	res := snap()
	fw := treeLine(res, "state/orgs/acme/config/firewall.txt")
	// What the write and restart tokens asked for is allowed only where the admin answered.
	if strings.Contains(fw, "read.example") || !strings.Contains(fw, "write.example") || strings.Contains(fw, "restart.example") || !strings.Contains(fw, "admin.example") || strings.Contains(fw, "mode off") {
		t.Errorf("the firewall after the four scopes: %s", fw)
	}
	if asked := treeLine(res, "state/orgs/acme/config/firewall.requests"); !strings.Contains(asked, "restart.example") {
		t.Errorf("what the restart token asked for is gone: %s", asked)
	}
	n := 0
	for _, call := range res.Calls {
		if strings.Contains(call, `"up" "-d" "--force-recreate"`) {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d restarts ran, want the restart scope's and the admin scope's", n)
	}
	if strings.Contains(asJSON(res.Tree), "orgs/globex/org.env") || !strings.Contains(asJSON(res.Tree), "orgs/acme/org.env") {
		t.Errorf("after the admin scope's destroy, globex is still there, or acme isn't")
	}
	// The socket still needs no token.
	if _, err := c.OrgsList(ctx); err != nil {
		t.Errorf("the socket beside TCP: %v", err)
	}

	// The token commands: the token is printed once, and only its hash is kept.
	out := run(t, Berth(berthBin), Scenario{Args: []string{"serve", "token", "add", "ci", "--scope", "write"}, Files: twoOrgs})
	token := strings.TrimSpace(out.Stdout)
	stored := treeLine(out, "home/.config/berth/api/tokens.json")
	sum := sha256.Sum256([]byte(token))
	if out.Exit != 0 || !strings.HasPrefix(token, "berth_") || len(token) < 40 || strings.Contains(stored, token) ||
		!strings.Contains(stored, hex.EncodeToString(sum[:])) || !strings.HasPrefix(stored, "home/.config/berth/api/tokens.json 0600 ") {
		t.Errorf("token add: exit %d, stdout %q, stderr %q, stored %s", out.Exit, out.Stdout, out.Stderr, stored)
	}
	withTokens := merge(twoOrgs, map[string]File{"home/.config/berth/api/tokens.json": {Content: tokenFile(tokens), Mode: 0o600}})
	out = run(t, Berth(berthBin), Scenario{Args: []string{"serve", "token", "ls"}, Files: withTokens})
	if out.Exit != 0 || !strings.Contains(out.Stdout, "t-restart") || strings.Contains(out.Stdout+out.Stderr, "fixture-token") {
		t.Errorf("token ls: %d %q", out.Exit, out.Stdout)
	}
	out = run(t, Berth(berthBin), Scenario{Args: []string{"serve", "token", "rm", "t-write"}, Files: withTokens})
	if stored := treeLine(out, "home/.config/berth/api/tokens.json"); out.Exit != 0 || strings.Contains(stored, "t-write") || !strings.Contains(stored, "t-read") {
		t.Errorf("token rm: %d %q %s", out.Exit, out.Stderr, stored)
	}
	for _, args := range [][]string{{"serve", "token", "add", "Bad Name"}, {"serve", "token", "add", "x", "--scope", "root"}, {"serve", "token", "add", "t-read"}, {"serve", "token", "rm", "nope"}, {"--read-only", "serve", "token", "add", "x"}} {
		if out := run(t, Berth(berthBin), Scenario{Args: args, Files: withTokens}); out.Exit == 0 || strings.Contains(treeLine(out, "home/.config/berth/api/tokens.json"), `"x"`) {
			t.Errorf("%v was accepted: %q", args, out.Stdout)
		}
	}
}

// TestBerthViaDaemon: `berth --via-daemon <command>` runs the command on the server and prints
// what it prints there, with its exit code: the same as running it directly on the same state.
// Only the operations the API serves can go; the caller's scope applies; writes are audited.
func TestBerthViaDaemon(t *testing.T) {
	_, sock, snap := apiSession(t, twoOrgs, mcpRules)
	via := func(args ...string) Result {
		return run(t, Berth(berthBin), Scenario{Args: append([]string{"--via-daemon"}, args...), Files: map[string]File{}, Env: []string{"BERTH_SOCKET=" + sock}})
	}
	for _, args := range [][]string{{"ls"}, {"info", "acme"}, {"repo", "ls", "acme"}, {"env", "acme", "ls"},
		{"--output", "json", "ls"}, {"host", "ls"}, {"info", "nope"}, {"remote", "globex", "status"}, {"whoami", "acme"}} {
		direct := run(t, Berth(berthBin), Scenario{Args: args, Files: twoOrgs, Rules: mcpRules})
		got := run(t, Berth(berthBin), Scenario{Args: append([]string{"--via-daemon"}, args...), Files: map[string]File{}, Env: []string{"BERTH_SOCKET=" + sock}})
		if got.Exit != direct.Exit || got.Stdout != direct.Stdout || got.Stderr != direct.Stderr {
			t.Errorf("--via-daemon %v:\n exit %d, stdout %q, stderr %q\ndirectly:\n exit %d, stdout %q, stderr %q", args, got.Exit, got.Stdout, got.Stderr, direct.Exit, direct.Stdout, direct.Stderr)
		}
		if len(got.Calls) != 0 {
			t.Errorf("--via-daemon %v ran commands on the client: %v", args, got.Calls)
		}
	}
	// fw show names the allowlist's file, which is the server's.
	for _, args := range [][]string{{"fw", "acme", "show"}, {"fw", "acme"}} {
		if out := via(args...); out.Exit != 0 || !strings.Contains(out.Stdout, "/state/orgs/acme/config/firewall.txt") || !strings.Contains(out.Stdout, "live: on (12 entries)") {
			t.Errorf("--via-daemon %v: %d %q %q", args, out.Exit, out.Stdout, out.Stderr)
		}
	}
	// A write happens on the server's state, not the client's.
	out := via("fw", "acme", "allow", "via.example")
	if out.Exit != 0 || !strings.Contains(out.Stdout, "allowed: via.example") || len(out.Tree) > 3 {
		t.Errorf("a write through the daemon: %d %q %q, the client's tree: %v", out.Exit, out.Stdout, out.Stderr, out.Tree)
	}
	// A process's variable given on the command line, through the daemon or POST /v1/cli: refused,
	// and audited with its name only.
	out = via("proc", "acme", "start", "worker", "--env", "API_KEY=sk-via-SECRET", "--", "worker")
	if out.Exit == 0 || !strings.Contains(out.Stderr, "never on the command line") || strings.Contains(out.Stdout+out.Stderr, "sk-via-SECRET") {
		t.Errorf("--via-daemon proc start --env NAME=value: %d %q %q", out.Exit, out.Stdout, out.Stderr)
	}
	var cerr strings.Builder
	if code, err := apiclient.Unix(sock).CLI(context.Background(), []string{"proc", "acme", "start", "worker", "--env=API_KEY=sk-cli-SECRET", "--", "worker", "--env", "kept"}, "", io.Discard, &cerr); err != nil || code == 0 ||
		strings.Contains(cerr.String(), "sk-cli-SECRET") || !strings.Contains(cerr.String(), "--env API_KEY: a variable's value is never on the command line") {
		t.Errorf("POST /v1/cli proc start --env=NAME=value: %d %v %q", code, err, cerr.String())
	}
	// A server reads no file a caller names, and has no stdin of theirs: the values go in the body.
	for _, args := range [][]string{
		{"proc", "acme", "start", "x", "--env-file", "../state/orgs/globex/org.env", "--", "sh"},
		{"proc", "acme", "start", "x", "--env", "API_KEY", "--", "sh"},
	} {
		var serr strings.Builder
		code, err := apiclient.Unix(sock).CLI(context.Background(), args, "", io.Discard, &serr)
		if err != nil || code == 0 || !strings.Contains(serr.String(), "pass the values as env in the body of POST /v1/orgs/{org}/processes/{name}") ||
			strings.Contains(serr.String(), "test@example.com") {
			t.Errorf("POST /v1/cli %v: %d %v %q", args, code, err, serr.String())
		}
	}
	if out := via("proc", "acme", "start", "x", "--env-file", "../state/orgs/globex/org.env", "--", "sh"); out.Exit == 0 || !strings.Contains(out.Stderr, "POST /v1/orgs/{org}/processes/{name}") {
		t.Errorf("--via-daemon proc start --env-file: %d %q", out.Exit, out.Stderr)
	}
	res := snap()
	if hasCall(res, "berth-proc\" \"start\" \"x\"") || strings.Contains(strings.Join(auditLines(t, res), "\n"), "test@example.com") || strings.Contains(serveStderr.String(), "test@example.com") {
		t.Errorf("a refused --env-file started a process, or its file's values got out:\n%s", strings.Join(res.Calls, "\n"))
	}
	if audit := strings.Join(auditLines(t, res), "\n"); strings.Contains(audit, "sk-via-SECRET") || strings.Contains(audit, "sk-cli-SECRET") ||
		!strings.Contains(audit, `cli proc start|failed|{"args":["acme","start","worker","--env","API_KEY=***","--","worker"]}`) ||
		!strings.Contains(audit, `cli proc start|failed|{"args":["acme","start","worker","--env=API_KEY=***","--","worker","--env","kept"]}`) {
		t.Errorf("the audit log has a variable's value, or not its name:\n%s", audit)
	}
	if !strings.Contains(treeLine(res, "state/orgs/acme/config/firewall.txt"), "via.example") {
		t.Error("the server's firewall.txt didn't change")
	}
	if audit := strings.Join(auditLines(t, res), "\n"); !strings.Contains(audit, `cli fw allow|ok|{"args":["acme","allow","via.example"]}`) {
		t.Errorf("the audit log: %s", audit)
	}
	// What needs a terminal, or has no endpoint, doesn't go; and without a server it says so.
	for _, args := range [][]string{{"shell", "acme"}, {"claude", "acme"}, {"auth", "acme"}, {"host", "create", "t-box", "--provider", "hetzner"}, {"serve"}, {"tui"}} {
		if out := via(args...); out.Exit != 1 || !strings.Contains(out.Stderr, "can't go through the daemon") {
			t.Errorf("--via-daemon %v: %d %q", args, out.Exit, out.Stderr)
		}
	}
	out = run(t, Berth(berthBin), Scenario{Args: []string{"--via-daemon", "ls"}, Files: twoOrgs, Env: []string{"BERTH_SOCKET=/tmp/berth-no-such.sock"}})
	if out.Exit != 1 || !strings.Contains(out.Stderr, "isn't answering") || out.Stdout != "" {
		t.Errorf("no server: %d %q %q", out.Exit, out.Stdout, out.Stderr)
	}
	// The endpoint itself refuses a command the API doesn't serve, whoever asks.
	c := apiclient.Unix(sock)
	var errb strings.Builder
	for _, args := range [][]string{{"auth", "acme"}, {"shell", "acme"}, {"--home", "/tmp/x", "ls"}, {"nope"}, {"attach", "acme"}} {
		errb.Reset()
		if code, err := c.CLI(context.Background(), args, "", io.Discard, &errb); err != nil || code != 1 || !strings.Contains(errb.String(), "berth: ") {
			t.Errorf("POST /v1/cli %v: exit %d, %v, %q", args, code, err, errb.String())
		}
	}

	// A read-only server refuses the write, and says why.
	_, sock, _ = apiSession(t, twoOrgs, mcpRules, "--read-only")
	if out := via("fw", "acme", "allow", "ro.example"); out.Exit != 1 || !strings.Contains(out.Stderr, "may only read") {
		t.Errorf("a write through a read-only daemon: %d %q", out.Exit, out.Stderr)
	}
	if out := via("restart", "acme"); out.Exit != 1 || !strings.Contains(out.Stderr, "may not") {
		t.Errorf("a restart through a read-only daemon: %d %q", out.Exit, out.Stderr)
	}
}

// bearer adds a token to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(req)
}

// TestBerthMCPOverHTTP: the MCP server at /mcp, behind the API's access: on the socket for its
// owner; on TCP for a token, whose scope decides what its tools may do.
func TestBerthMCPOverHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tokens := map[string]string{"read": "berth_READ-fixture-token", "write": "berth_WRITE-fixture-token", "restart": "berth_RESTART-fixture-token", "admin": "berth_ADMIN-fixture-token"}
	files := merge(twoOrgs, map[string]File{"home/.config/berth/api/tokens.json": {Content: tokenFile(tokens), Mode: 0o600}})
	sockClient, _, snap := apiSessionArgs(t, files, mcpRules, []string{"--listen", "127.0.0.1:0"})
	var addr, print string
	for i := 0; i < 100 && addr == ""; i++ {
		if m := regexp.MustCompile(`https://(127\.0\.0\.1:\d+) \(TLS, tokens; certificate sha256 ([0-9a-f]{64})\)`).FindStringSubmatch(serveStderr.String()); m != nil {
			addr, print = m[1], m[2]
		}
		time.Sleep(20 * time.Millisecond)
	}
	connect := func(endpoint string, hc *http.Client) (*mcp.ClientSession, error) {
		client := mcp.NewClient(&mcp.Implementation{Name: "berth-http", Version: "0"}, nil)
		return client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, MaxRetries: -1}, nil)
	}
	tcp := func(token string) *http.Client {
		hc := apiclient.TCP(addr, "", print).HTTP
		return &http.Client{Transport: bearer{token, hc.Transport}}
	}
	call := func(cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := asJSON(res.StructuredContent)
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		return text, res.IsError
	}

	// No token: no session.
	if cs, err := connect("https://"+addr+"/mcp", apiclient.TCP(addr, "", print).HTTP); err == nil {
		_ = cs.Close()
		t.Error("MCP over TCP connected without a token")
	}
	// A read token: the tools are there, reads answer, writes are refused.
	cs, err := connect("https://"+addr+"/mcp", tcp(tokens["read"]))
	if err != nil {
		t.Fatal(err)
	}
	if list, err := cs.ListTools(ctx, nil); err != nil || len(list.Tools) < 20 {
		t.Fatalf("tools over HTTP: %v", err)
	}
	if text, isErr := call(cs, "orgs_list", nil); isErr || !strings.Contains(text, `"name":"acme"`) {
		t.Errorf("orgs_list: %s", text)
	}
	if text, isErr := call(cs, "firewall_allow", map[string]any{"org": "acme", "entries": []string{"mcp-read.example"}}); !isErr || !strings.Contains(text, "this caller may only read: refused") {
		t.Errorf("a write with a read token: %s", text)
	}
	_ = cs.Close()
	// A write token writes, and may not restart.
	if cs, err = connect("https://"+addr+"/mcp", tcp(tokens["write"])); err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(cs, "firewall_allow", map[string]any{"org": "acme", "entries": []string{"mcp-write.example"}}); !isErr || !strings.Contains(text, "the owner is asked") {
		t.Errorf("widening with a write token: %s", text)
	}
	if text, isErr := call(cs, "firewall_deny", map[string]any{"org": "acme", "entries": []string{"pypi.org"}}); isErr {
		t.Errorf("narrowing with a write token: %s", text)
	}
	if text, isErr := call(cs, "org_restart", map[string]any{"org": "acme", "confirm": "acme"}); !isErr || !strings.Contains(text, "refused") {
		t.Errorf("a restart with a write token: %s", text)
	}
	_ = cs.Close()
	// The socket: its owner, no token.
	if cs, err = connect(sockClient.Base+"/mcp", sockClient.HTTP); err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(cs, "org_restart", map[string]any{"org": "acme"}); !isErr || !strings.Contains(text, "confirm") {
		t.Errorf("a restart without confirm over the socket: %s", text)
	}
	if text, isErr := call(cs, "org_restart", map[string]any{"org": "acme", "confirm": "acme"}); isErr {
		t.Errorf("a confirmed restart over the socket: %s", text)
	}
	_ = cs.Close()
	res := snap()
	fw := treeLine(res, "state/orgs/acme/config/firewall.txt")
	asked := treeLine(res, "state/orgs/acme/config/firewall.requests")
	if strings.Contains(fw, "mcp-read.example") || strings.Contains(fw, "mcp-write.example") || !strings.Contains(asked, "mcp-write.example") || !hasCall(res, `"up" "-d" "--force-recreate"`) {
		t.Errorf("after MCP over HTTP: firewall %s", fw)
	}
}
