package host

import (
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/ar4mirez/berth"
)

// TestNewOrgSpec: compose.yml for one org, with variables looked up as compose does (the process's
// environment first, then org.env) and compose.yml's defaults (#43). The integration suite checks
// the same against `docker compose config` (TestOrgSpecMatchesCompose).
func TestNewOrgSpec(t *testing.T) {
	env := map[string]string{"ORG": "acme", "ORG_DIR": "/s/orgs/acme", "BIND_ADDR": "100.64.0.7", "HOST_UID": "1000", "HOST_GID": "1000", "CPUS": "2"}
	org := map[string]string{"SSH_PORT": "2201", "TTYD_PORT": "7601", "BIND_ADDR": "0.0.0.0", "CPUS": "6", "MEM_LIMIT": "4g"}
	s, err := NewOrgSpec(env, org, "/s/orgs/acme/org.env")
	if err != nil {
		t.Fatal(err)
	}
	want := OrgSpec{
		Project: "claude-acme", Name: "claude-acme", Hostname: "acme",
		Image: "claude-env:latest", BuildContext: "./image",
		BuildArgs: map[string]string{"USER_UID": "1000", "USER_GID": "1000", "CLAUDE_CODE_VERSION": ""},
		EnvFile:   "/s/orgs/acme/org.env",
		Env:       map[string]string{"ORG": "acme", "HOST_UID": "1000", "HOST_GID": "1000"},
		// The process's BIND_ADDR and CPUS win over org.env's, as with compose.
		Ports:  []PortSpec{{"100.64.0.7", "2201", "2222"}, {"100.64.0.7", "7601", "7681"}},
		CapAdd: []string{"NET_ADMIN", "NET_RAW"},
		Memory: "4g", CPUs: "2", Restart: "unless-stopped",
	}
	for _, m := range orgMounts {
		want.Mounts = append(want.Mounts, MountSpec{Source: "/s/orgs/acme/" + m.dir, Target: m.target, ReadOnly: m.ro})
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("got  %+v\nwant %+v", s, want)
	}
	// berth's image, rootless Podman, and compose.yml's defaults for what isn't set.
	s, err = NewOrgSpec(map[string]string{"ORG": "acme", "ORG_DIR": "/d", "CLAUDE_ENV_IMAGE": "berth/claude-env", "IMAGE_TAG": "0123456789ab",
		"CLAUDE_ENV_IMAGE_DIR": "/s/berth/image", "BERTH_USERNS": "keep-id", "BERTH_USER": "0:0"}, map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}, "/d/org.env")
	if err != nil || s.Image != "berth/claude-env:0123456789ab" || s.BuildContext != "/s/berth/image" || s.UsernsMode != "keep-id" || s.User != "0:0" ||
		s.Memory != "8g" || s.CPUs != "4" || s.Ports[0].HostIP != "127.0.0.1" || s.BuildArgs["USER_UID"] != "1000" || s.Env["HOST_UID"] != "" {
		t.Errorf("berth's image, rootless, defaults: %v %+v", err, s)
	}
	for _, c := range []struct{ env, org map[string]string }{
		{map[string]string{"ORG_DIR": "/d"}, map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}},
		{map[string]string{"ORG": "acme", "ORG_DIR": "/d"}, map[string]string{"SSH_PORT": "1"}},
	} {
		if _, err := NewOrgSpec(c.env, c.org, "/d/org.env"); err == nil {
			t.Errorf("accepted %v %v", c.env, c.org)
		}
	}
}

// TestOrgSpecSocketMounts: an org's socket mounts (#216) are binds after compose.yml's, each a
// socket's directory read-write, as the second compose file berth writes adds them; compose's
// arguments with both files label the container with both, as compose does.
func TestOrgSpecSocketMounts(t *testing.T) {
	env := map[string]string{"ORG": "acme", "ORG_DIR": "/d", "BERTH_SOCKET_MOUNTS": `[["/run/agent","/run/berth-mounts/agent"]]`}
	s, err := NewOrgSpec(env, map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}, "/d/org.env")
	if err != nil {
		t.Fatal(err)
	}
	if last := s.Mounts[len(s.Mounts)-1]; len(s.Mounts) != len(orgMounts)+1 || last != (MountSpec{Source: "/run/agent", Target: "/run/berth-mounts/agent"}) {
		t.Errorf("mounts: %+v", s.Mounts)
	}
	env["BERTH_SOCKET_MOUNTS"] = "not json"
	if _, err := NewOrgSpec(env, map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}, "/d/org.env"); err == nil {
		t.Error("a broken BERTH_SOCKET_MOUNTS was taken")
	}

	file, envFile, verb := composeFiles([]string{"-f", "/s/berth/compose.yml", "-f", "/s/berth-orgs/acme/mounts.compose.yml", "--env-file", "/d/org.env", "up", "-d"})
	if file != "/s/berth/compose.yml,/s/berth-orgs/acme/mounts.compose.yml" || envFile != "/d/org.env" || !reflect.DeepEqual(verb, []string{"up", "-d"}) {
		t.Errorf("composeFiles: %q %q %q", file, envFile, verb)
	}
	l := s.labels(file)
	if l["com.docker.compose.project.config_files"] != file || l["com.docker.compose.project.working_dir"] != "/s/berth" {
		t.Errorf("labels: %v", l)
	}
}

// TestOrgSpecMediated: compose.mediated.yml for an org whose credentials are mediated: the env file
// berth made, the mode, none of the credential mounts, the config folder under /run with its secrets
// folder covered, and the same socket mounts.
func TestOrgSpecMediated(t *testing.T) {
	env := map[string]string{"ORG": "acme", "ORG_DIR": "/d", "HOST_UID": "1000", "HOST_GID": "1000",
		"BERTH_CREDENTIALS": "mediated", "BERTH_ENV_FILE": "/s/berth-orgs/acme/mediated.env",
		"BERTH_SOCKET_MOUNTS": `[["/run/agent","/run/berth-mounts/agent"]]`}
	org := map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}
	s, err := NewOrgSpec(env, org, "/d/org.env")
	if err != nil {
		t.Fatal(err)
	}
	if s.EnvFile != "/s/berth-orgs/acme/mediated.env" || s.Env["BERTH_CREDENTIALS"] != "mediated" {
		t.Errorf("env: %q %v", s.EnvFile, s.Env)
	}
	want := []MountSpec{
		{Source: "/d/workspace", Target: "/workspace"}, {Source: "/d/mise", Target: "/home/node/.mise"},
		{Source: "/d/config", Target: "/run/berth-config", ReadOnly: true}, {Source: "/d/quarantine", Target: "/quarantine"},
		{Source: "/run/agent", Target: "/run/berth-mounts/agent"},
	}
	if !reflect.DeepEqual(s.Mounts, want) || !reflect.DeepEqual(s.Tmpfs, []string{"/run/berth-config/secrets"}) {
		t.Errorf("mounts: %+v, tmpfs %v", s.Mounts, s.Tmpfs)
	}
	body, err := s.createBody([][2]string{{"MODEL_URL", "http://localhost:8080"}, {"BERTH_CREDENTIALS", "stored"}}, "/s/berth/compose.mediated.yml")
	if err != nil {
		t.Fatal(err)
	}
	// environment: wins over the env file's lines, as with compose.
	if got := body["Env"]; !reflect.DeepEqual(got, []string{"MODEL_URL=http://localhost:8080", "BERTH_CREDENTIALS=mediated", "ORG=acme", "HOST_UID=1000", "HOST_GID=1000"}) {
		t.Errorf("Env: %v", got)
	}
	if got := body["HostConfig"].(map[string]any)["Mounts"]; !reflect.DeepEqual(got, []map[string]any{{"Type": "tmpfs", "Target": "/run/berth-config/secrets", "ReadOnly": true}}) {
		t.Errorf("Mounts: %v", got)
	}
	delete(env, "BERTH_ENV_FILE")
	if _, err := NewOrgSpec(env, org, "/d/org.env"); err == nil {
		t.Error("mediated without its env file was taken")
	}
}

// TestMediatedComposeDiffersOnlyInCredentials: compose.mediated.yml, parsed, is compose.yml without
// the credential stores. A change to compose.yml that it doesn't follow fails here.
func TestMediatedComposeDiffersOnlyInCredentials(t *testing.T) {
	parse := func(name string) map[string]any {
		b, err := fs.ReadFile(berth.Assets, name)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return m
	}
	want := parse("compose.yml")
	svc := want["services"].(map[string]any)["claude"].(map[string]any)
	svc["env_file"] = "${BERTH_ENV_FILE:?BERTH_ENV_FILE not set}"
	svc["environment"].(map[string]any)["BERTH_CREDENTIALS"] = "mediated"
	drop := map[string]bool{
		"${ORG_DIR}/claude:/home/node/.claude":      true,
		"${ORG_DIR}/home-config:/home/node/.config": true,
		"${ORG_DIR}/ssh:/opt/claude-secrets/ssh:ro": true,
		"${ORG_DIR}/sshd:/etc/ssh/keys":             true,
		"${ORG_DIR}/config:/config:ro":              true,
	}
	var vols []any
	for _, v := range svc["volumes"].([]any) {
		if !drop[v.(string)] {
			vols = append(vols, v)
		}
	}
	if len(vols) != len(svc["volumes"].([]any))-len(drop) {
		t.Fatalf("compose.yml no longer has every credential mount: %v", svc["volumes"])
	}
	svc["volumes"] = append(vols, "${ORG_DIR}/config:/run/berth-config:ro",
		map[string]any{"type": "tmpfs", "target": "/run/berth-config/secrets", "read_only": true})
	got := parse("compose.mediated.yml")
	gv := got["services"].(map[string]any)["claude"].(map[string]any)["volumes"].([]any)
	sortVolumes := func(v []any) {
		sort.Slice(v, func(i, j int) bool { return fmt.Sprint(v[i]) < fmt.Sprint(v[j]) })
	}
	sortVolumes(gv)
	sortVolumes(svc["volumes"].([]any))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("compose.mediated.yml:\n%v\nwant:\n%v", got, want)
	}
}
