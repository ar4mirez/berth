package app

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/ops"
)

// Credentials mode (internal/ops/credentials.go, docs/api.md#mediated-credentials; berth-only):
// whether an org's container is given its credential stores and variables, or none of them because
// something outside it does what needs them.

// CredentialsModes are the two, for the command line.
var CredentialsModes = []string{ops.CredentialsStored, ops.CredentialsMediated}

// Credentials is `berth org credentials <org> [stored|mediated]`.
func (a *App) Credentials(ctx context.Context, o string, args []string) error {
	usage := ops.Usage("usage: %s org credentials <org> [%s|%s]", Tool, ops.CredentialsStored, ops.CredentialsMediated)
	if len(args) > 1 {
		return usage
	}
	if len(args) == 0 {
		if err := a.needOrg(o); err != nil {
			return err
		}
		c, err := ops.GetCredentials(ctx, a, o)
		if err != nil {
			return err
		}
		if a.Output == OutputJSON {
			return a.writeJSON(c)
		}
		sayf(a.Stdout, "%s=%s\n", contract.CredentialsVar, c.Mode)
		a.sayWithheld(c)
		if c.Pending {
			sayf(a.Stdout, "The running container was made under the other mode: it changes with %s restart %s\n", Tool, o)
		}
		return nil
	}
	mode := args[0]
	if mode != ops.CredentialsStored && mode != ops.CredentialsMediated {
		return usage
	}
	if err := a.writable(o, "change "+o+"'s credentials mode"); err != nil {
		return err
	}
	if err := a.setCredentialsMode(o, mode); err != nil {
		return err
	}
	c, err := ops.GetCredentials(ctx, a, o)
	if err != nil {
		return err
	}
	if a.Output == OutputJSON {
		return a.writeJSON(c)
	}
	sayf(a.Stdout, "%s=%s. Nothing was restarted; it applies at the org's next start: %s restart %s\n", contract.CredentialsVar, mode, Tool, o)
	a.sayWithheld(c)
	return nil
}

func (a *App) sayWithheld(c ops.Credentials) {
	if len(c.Withheld) > 0 {
		sayf(a.Stdout, "Kept on the host and not given to the container: %s\n", strings.Join(c.Withheld, ", "))
	}
}

func (a *App) setCredentialsMode(o, mode string) error {
	return a.Orgs.Set(o, contract.CredentialsVar, mode) // under the state root's lock
}

// refuseMediated refuses, for an org with mediated credentials, what would give its container a
// credential or a login.
func (a *App) refuseMediated(o, what string) error {
	if !ops.Mediated(a, o) {
		return nil
	}
	e := ops.State("%s's credentials are mediated: %s", o, what)
	e.Hint = fmt.Sprintf("to keep credentials in the org again: %s org credentials %s %s", Tool, o, ops.CredentialsStored)
	return e
}

// refuseCredentialVar is refuseMediated for a variable that is a credential.
func (a *App) refuseCredentialVar(o, key, value string) error {
	check := ops.CredentialCheck(key, value)
	if check == "" {
		return nil
	}
	return a.refuseMediated(o, key+" is a credential (matched by "+check+"), which its container isn't given")
}

// mediatedEnvFile is the env file an org with mediated credentials runs with (ops.MediatedEnv), in
// the org's directory under berth's state. An up writes it anew, and covers the secrets folder,
// which must be there for that; any other compose command only needs a file that exists.
func (a *App) mediatedEnvFile(o string, up bool) (string, error) {
	file := path.Join(a.orgContextDir(o), "mediated.env")
	if !up {
		if a.isFile(file) {
			return file, nil
		}
		return "/dev/null", nil
	}
	env, err := a.Host.FS.ReadFile(a.Orgs.EnvPath(o))
	if err != nil {
		return "", err
	}
	files, err := ops.VariableFiles(a, o)
	if err != nil {
		return "", err
	}
	out, withheld, err := ops.MediatedEnv(env, files)
	if err != nil {
		return "", err
	}
	// The empty folder that covers it needs the folder: the config folder is mounted read-only.
	secrets := path.Join(a.Orgs.Dir, o, "config", "secrets")
	if !a.isDir(secrets) {
		if err := a.Host.FS.MkdirAll(secrets, 0o700); err != nil {
			return "", err
		}
	}
	if err := a.Host.FS.MkdirAll(path.Join(a.Orgs.Dir, o, "empty"), 0o555); err != nil {
		return "", err
	}
	if err := a.Host.FS.MkdirAll(path.Dir(file), 0o755); err != nil {
		return "", err
	}
	if err := a.Host.FS.WriteFileAtomic(file, out, 0o600); err != nil {
		return "", err
	}
	if len(withheld) > 0 {
		sayf(a.Stderr, "Mediated credentials: kept on the host and not given to the container: %s\n", strings.Join(withheld, ", "))
	}
	return file, nil
}
