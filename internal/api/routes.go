// Package api is berth's HTTP API (#62): `berth serve`.
//
// It serves the same tools the MCP server has (internal/mcpsrv), each an operation of the catalog
// (internal/ops), which decides what a caller may do: a read always runs; a write needs a caller
// that may write; an operation that restarts a container needs one that may restart, and the org's
// name again as `confirm`. Secret values are never returned, and every write asked for is in the
// audit log.
package api

import (
	"reflect"
	"strings"
)

// Version is the API's: every path starts with it.
const Version = "v1"

// Route is one endpoint: a tool, and where its arguments come from. The ones named in braces in
// Path come from the path, the ones in Query from the query string, and the rest from a JSON body.
type Route struct {
	Method, Path string
	// Tool is the tool it serves, by its name in internal/mcpsrv.
	Tool  string
	Query []string
}

// Routes are the API's endpoints. The OpenAPI document (docs/api/openapi.json), the server and the
// Go client (internal/apiclient) are all made from this table, so they can't disagree.
var Routes = []Route{
	{Method: "GET", Path: "/v1/hosts", Tool: "hosts_list"},
	{Method: "GET", Path: "/v1/orgs", Tool: "orgs_list"},
	{Method: "GET", Path: "/v1/accounts", Tool: "org_accounts", Query: []string{"orgs"}},
	{Method: "GET", Path: "/v1/backups", Tool: "backups_list", Query: []string{"org"}},
	{Method: "POST", Path: "/v1/backups", Tool: "backup_create"},
	{Method: "GET", Path: "/v1/schedule", Tool: "schedule_status"},
	{Method: "GET", Path: "/v1/orgs/{org}", Tool: "org_info"},
	{Method: "GET", Path: "/v1/orgs/{org}/remote", Tool: "remote_status"},
	{Method: "GET", Path: "/v1/orgs/{org}/logs", Tool: "org_logs", Query: []string{"lines"}},
	{Method: "GET", Path: "/v1/orgs/{org}/firewall", Tool: "firewall_show"},
	{Method: "GET", Path: "/v1/orgs/{org}/firewall/presets", Tool: "firewall_presets"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/test", Tool: "firewall_test"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/allow", Tool: "firewall_allow"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/deny", Tool: "firewall_deny"},
	// What the firewall refused and the owner is asked about. Answering takes the admin scope.
	{Method: "GET", Path: "/v1/asks", Tool: "asks_all"},
	{Method: "GET", Path: "/v1/orgs/{org}/firewall/asks", Tool: "firewall_asks", Query: []string{"all"}},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/asks/{id}", Tool: "firewall_answer"},
	// The narrow list: the admin scope.
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/narrow", Tool: "firewall_narrow"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/firewall/narrow", Tool: "firewall_unnarrow"},
	// Held narrowings, for one run: only within the allowlist, so the write scope is enough (#261).
	{Method: "GET", Path: "/v1/orgs/{org}/egress", Tool: "egress_show"},
	{Method: "PUT", Path: "/v1/orgs/{org}/egress/{holder}", Tool: "egress_hold"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/egress/{holder}", Tool: "egress_lift"},
	{Method: "GET", Path: "/v1/orgs/{org}/repos", Tool: "repos_list"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos", Tool: "repo_add"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/repos/{dir}", Tool: "repo_remove"},
	// Managed checkouts: an orchestrator's own folders, bound from the host to a registered repo.
	{Method: "GET", Path: "/v1/orgs/{org}/checkouts", Tool: "checkouts_list"},
	{Method: "PUT", Path: "/v1/orgs/{org}/checkouts/{prefix}", Tool: "checkout_set"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/checkouts/{prefix}", Tool: "checkout_remove"},
	{Method: "GET", Path: "/v1/orgs/{org}/env", Tool: "env_list"},
	{Method: "GET", Path: "/v1/orgs/{org}/packages", Tool: "packages_list"},
	// What a running org's container holds: kinds of value and mounts, never a value.
	{Method: "GET", Path: "/v1/orgs/{org}/inspect", Tool: "org_inspect"},
	// Socket mounts (#216).
	{Method: "GET", Path: "/v1/orgs/{org}/mounts", Tool: "mounts_list"},
	{Method: "PUT", Path: "/v1/orgs/{org}/mounts/{name}", Tool: "mount_set"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/mounts/{name}", Tool: "mount_remove"},
	// Whether the org's container gets its credentials, or none of them.
	{Method: "GET", Path: "/v1/orgs/{org}/credentials", Tool: "credentials_show"},
	{Method: "PUT", Path: "/v1/orgs/{org}/credentials", Tool: "credentials_set"},
	// Placement proofs (#216).
	{Method: "GET", Path: "/v1/placement/keys", Tool: "placement_keys"},
	// Pinned tools (#216).
	{Method: "GET", Path: "/v1/orgs/{org}/tools", Tool: "tools_list"},
	{Method: "PUT", Path: "/v1/orgs/{org}/tools/{name}", Tool: "tool_set"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/tools/{name}", Tool: "tool_remove"},
	// Supervised processes (#216); their log is followed at /v1/orgs/{org}/processes/{name}/logs/follow.
	{Method: "GET", Path: "/v1/orgs/{org}/processes", Tool: "processes_list"},
	{Method: "POST", Path: "/v1/orgs/{org}/processes/{name}", Tool: "process_start"},
	{Method: "GET", Path: "/v1/orgs/{org}/processes/{name}", Tool: "process_show"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/processes/{name}", Tool: "process_stop"},
	{Method: "POST", Path: "/v1/orgs/{org}/up", Tool: "org_up"},
	{Method: "POST", Path: "/v1/orgs/{org}/restart", Tool: "org_restart"},
	{Method: "POST", Path: "/v1/orgs/{org}/down", Tool: "org_down"},
	// More of the catalog (#167): what the dashboards do beyond the first set.
	{Method: "POST", Path: "/v1/orgs", Tool: "org_create"},
	{Method: "DELETE", Path: "/v1/orgs/{org}", Tool: "org_destroy"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/on", Tool: "firewall_on"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/off", Tool: "firewall_off"},
	{Method: "POST", Path: "/v1/orgs/{org}/firewall/reload", Tool: "firewall_reload"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos/sync", Tool: "repo_sync"},
	{Method: "GET", Path: "/v1/packages/presets", Tool: "package_presets"},
	{Method: "POST", Path: "/v1/orgs/{org}/packages", Tool: "packages_add"},
	{Method: "POST", Path: "/v1/orgs/{org}/packages/remove", Tool: "packages_remove"},
	{Method: "POST", Path: "/v1/orgs/{org}/remote/restart", Tool: "remote_restart"},
	{Method: "GET", Path: "/v1/orgs/{org}/repos/audit", Tool: "repo_audit"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos/adopt", Tool: "repo_adopt"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos/new", Tool: "repo_new"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos/policy", Tool: "repo_policy_set"},
	{Method: "DELETE", Path: "/v1/orgs/{org}/env/{name}", Tool: "env_unset"},
	{Method: "GET", Path: "/v1/orgs/{org}/remote/logs", Tool: "remote_logs"},
	{Method: "POST", Path: "/v1/orgs/{org}/logout", Tool: "org_logout"},
	{Method: "POST", Path: "/v1/orgs/{org}/packages/build", Tool: "packages_build"},
	{Method: "POST", Path: "/v1/schedule", Tool: "schedule_on"},
	{Method: "DELETE", Path: "/v1/schedule", Tool: "schedule_off"},
	{Method: "POST", Path: "/v1/schedule/run", Tool: "schedule_run"},
	{Method: "POST", Path: "/v1/image/pull", Tool: "image_pull"},
	{Method: "POST", Path: "/v1/hosts", Tool: "host_add"},
	{Method: "DELETE", Path: "/v1/hosts/{host}", Tool: "host_remove"},
	{Method: "POST", Path: "/v1/hosts/{host}/rotate-access", Tool: "host_rotate_access"},
	{Method: "GET", Path: "/v1/hosts/{host}/guard", Tool: "host_guard_status"},
	{Method: "POST", Path: "/v1/hosts/{host}/guard/on", Tool: "host_guard_on"},
	{Method: "POST", Path: "/v1/hosts/{host}/guard/off", Tool: "host_guard_off"},
	{Method: "POST", Path: "/v1/orgs/{org}/rehydrate", Tool: "org_rehydrate"},
	{Method: "POST", Path: "/v1/orgs/{org}/run", Tool: "org_run"},
	{Method: "POST", Path: "/v1/orgs/{org}/repos/publish", Tool: "repo_publish"},
	{Method: "POST", Path: "/v1/orgs/{org}/env/migrate", Tool: "env_migrate"},
	{Method: "POST", Path: "/v1/image/build", Tool: "image_build"},
	{Method: "POST", Path: "/v1/upgrade", Tool: "berth_upgrade"},
	{Method: "POST", Path: "/v1/backups/restore", Tool: "backup_restore"},
	{Method: "POST", Path: "/v1/orgs/{org}/migrate", Tool: "org_migrate"},
	// What takes a secret (#167, phase 3): the admin scope.
	{Method: "PUT", Path: "/v1/orgs/{org}/env/{name}", Tool: "env_set"},
	{Method: "GET", Path: "/v1/orgs/{org}/env/pending", Tool: "env_pending"},
	{Method: "POST", Path: "/v1/orgs/{org}/env/accept", Tool: "env_accept"},
	{Method: "PUT", Path: "/v1/orgs/{org}/token", Tool: "token_set"},
	{Method: "POST", Path: "/v1/orgs/{org}/password/rotate", Tool: "password_rotate"},
	{Method: "GET", Path: "/v1/orgs/{org}/password", Tool: "password_show"},
	{Method: "POST", Path: "/v1/backups/key", Tool: "backup_keygen"},
	{Method: "GET", Path: "/v1/tokens", Tool: "api_tokens_list"},
	{Method: "POST", Path: "/v1/tokens", Tool: "api_token_add"},
	{Method: "DELETE", Path: "/v1/tokens/{name}", Tool: "api_token_remove"},
}

// PathArgs are the arguments a route takes from its path.
func (r Route) PathArgs() []string {
	var out []string
	for _, seg := range strings.Split(r.Path, "/") {
		if strings.HasPrefix(seg, "{") {
			out = append(out, strings.Trim(seg, "{}"))
		}
	}
	return out
}

// Arg is one argument of a tool, from its input type.
type Arg struct {
	Name, Description string
	Type              reflect.Type
	// Required is false for an argument the tool has a default for (omitempty).
	Required bool
	// In is where a route takes it from: "path", "query" or "body".
	In string
	// Secret is true for an argument that holds a secret (the `secret` tag): it is taken, and
	// never given back or logged.
	Secret bool
	// Field is its field in the input type.
	Field string
}

// Args are a route's arguments, in the input type's order.
func (r Route) Args(in reflect.Type) []Arg {
	var out []Arg
	for i := 0; i < in.NumField(); i++ {
		f := in.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		a := Arg{Name: name, Description: f.Tag.Get("jsonschema"), Type: f.Type, Required: !strings.Contains(opts, "omitempty"), In: "body", Field: f.Name, Secret: f.Tag.Get("secret") != ""}
		for _, p := range r.PathArgs() {
			if p == name {
				a.In, a.Required = "path", true
			}
		}
		for _, q := range r.Query {
			if q == name {
				a.In = "query"
			}
		}
		if name == "confirm" {
			a.Description = "the org's name again, exactly as in the path: the confirmation that stopping the work running in it was agreed to"
		}
		out = append(out, a)
	}
	return out
}
