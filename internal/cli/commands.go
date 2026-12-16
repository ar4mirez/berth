package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/ar4mirez/berth/internal/api"
	"github.com/ar4mirez/berth/internal/app"
	"github.com/ar4mirez/berth/internal/config"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/host/local"
	"github.com/ar4mirez/berth/internal/mcpsrv"
	"github.com/ar4mirez/berth/internal/ops"
	"github.com/ar4mirez/berth/internal/tui"
	"github.com/ar4mirez/berth/internal/upgrade"
	"github.com/ar4mirez/berth/internal/version"
	"github.com/ar4mirez/berth/internal/web"
)

// newUpgrader is what `berth upgrade` (and `schedule --host`, which installs this release on a
// host) fetches and verifies releases with: berth's releases on GitHub, and their Sigstore
// signatures. Tests replace it with a fake release. Without it every upgrade ended with "upgrade
// isn't available in this build" (#81).
var newUpgrader = func() *app.Upgrader {
	return &app.Upgrader{Client: upgrade.NewClient(), Verifier: upgrade.Sigstore{}}
}

// mcpCmd is `berth mcp [--allow-writes] [--allow-restarts]` (#61): an MCP server on stdio.
func mcpCmd() *cobra.Command {
	var writes, restarts bool
	c := reads(&cobra.Command{
		Use: "mcp [--allow-writes] [--allow-restarts]", Short: "an MCP server, for an agent to manage orgs through typed tools", Args: cobra.NoArgs,
		Long: "A Model Context Protocol server on stdin and stdout, for a local client (Claude Code, Claude Desktop).\n\n" +
			"It is read-only unless told otherwise: an agent can list hosts and orgs, read status, logs, the\n" +
			"firewall, repos, variable names, packages and backups.\n" +
			"  --allow-writes    also firewall allow/deny, repo add/remove, and taking backups\n" +
			"  --allow-restarts  also starting, restarting and stopping orgs, each call confirmed with the org's name\n" +
			"Secret values are never returned, and every change asked for is in the state root's audit.log.\n" +
			"docs/guides/mcp.md has the setup for Claude Code and Claude Desktop.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			st := stateFrom(cmd.Context())
			if (writes || restarts) && st.ReadOnly {
				return st.Writable("serve MCP with --allow-writes or --allow-restarts")
			}
			srv, _ := mcpsrv.New(mcpsrv.Options{
				AllowWrites: writes, AllowRestarts: restarts, Version: version.Version,
				// Each call gets its own App, printing into buffers: this process's stdout is the protocol's.
				NewApp: appMaker(st),
			})
			mode := "read-only"
			switch {
			case restarts:
				mode = "writes and restarts allowed"
			case writes:
				mode = "writes allowed"
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "berth mcp: serving on stdio (%s)\n", mode)
			in, ok := cmd.InOrStdin().(io.ReadCloser)
			if !ok {
				in = io.NopCloser(cmd.InOrStdin())
			}
			return srv.Run(cmd.Context(), &mcp.IOTransport{Reader: in, Writer: nopWriteCloser{cmd.OutOrStdout()}})
		},
	})
	c.Flags().BoolVar(&writes, "allow-writes", false, "let tools change orgs (firewall, repos, backups)")
	c.Flags().BoolVar(&restarts, "allow-restarts", false, "let tools start, restart and stop orgs too (implies --allow-writes)")
	return c
}

// appMaker makes Apps that print where they are told and read nothing: for a front end that owns
// the terminal or the process's stdout (the MCP server, the dashboard).
func appMaker(st config.State) func(stdout, stderr io.Writer) *app.App {
	return func(stdout, stderr io.Writer) *app.App {
		a := app.New(st, host.WithEngine(local.New(), st.Engine), strings.NewReader(""), stdout, stderr, os.Getenv)
		a.DefaultBind = st.Bind
		a.Self, _ = os.Executable()
		a.Invoked = invokedPath()
		a.Upgrader = newUpgrader() // berth_upgrade (#167): the API upgrades as the command does
		return a
	}
}

// serveCmd is `berth serve [--socket PATH] [--listen ADDR]` (#62): the API.
func serveCmd() *cobra.Command {
	var socket, listen, certFile, keyFile string
	var noUI bool
	c := reads(&cobra.Command{
		Use: "serve [--socket PATH] [--listen ADDR [--tls-cert FILE --tls-key FILE]] [--no-ui]", Short: "the API server: berth's operations over HTTP", Args: cobra.NoArgs,
		Long: "Serves berth's API (docs/api.md) on a Unix socket that only you can open: by default\n" +
			"$XDG_RUNTIME_DIR/berth.sock, or berth.sock in ~/.config/berth. Access there is the socket's file\n" +
			"permissions (0600): whoever can open it could run berth anyway.\n\n" +
			"--listen also serves it on TCP (127.0.0.1:8443, say), over TLS only, to callers with a token\n" +
			"(berth serve token add). The certificate is the one you give, or one berth makes and keeps in\n" +
			"~/.config/berth/api; its fingerprint is printed, for clients to pin.\n\n" +
			"Each endpoint is one of berth's operations, under the command line's rules: a restart needs the\n" +
			"org's name again as `confirm`, secret values are never returned, and every change asked for is\n" +
			"in the state root's audit.log. With --read-only it only reads. It runs until interrupted.\n\n" +
			"The web dashboard (docs/guides/web.md) is served beside the API, at /: its files need no token,\n" +
			"and what they show is the API's, under the same rules. --no-ui leaves it out.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			st := stateFrom(cmd.Context())
			if socket == "" {
				socket = api.SocketPath(os.Getenv)
			}
			opts := api.Options{Version: version.Version, ReadOnly: st.ReadOnly, NewApp: appMaker(st), Caller: api.Local, RunCLI: runFor(st), Terminal: terminalFor(st)}
			if !noUI {
				opts.UI = web.Handler()
			}
			a := appFor(cmd)
			var tcp net.Listener
			var tlsConf *tls.Config
			var print string
			if listen != "" {
				var cert tls.Certificate
				var err error
				switch {
				case (certFile == "") != (keyFile == ""):
					return &ops.Error{Kind: ops.KindUsage, Code: 1, Msg: "--tls-cert and --tls-key go together"}
				case certFile != "":
					if cert, err = tls.LoadX509KeyPair(certFile, keyFile); err != nil {
						return err
					}
					sum := sha256.Sum256(cert.Certificate[0])
					print = hex.EncodeToString(sum[:])
				default:
					host, _, _ := net.SplitHostPort(listen)
					name, _ := os.Hostname()
					if cert, print, err = a.APICertificate([]string{host, name}); err != nil {
						return err
					}
				}
				tlsConf = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
				if tcp, err = net.Listen("tcp", listen); err != nil {
					return err
				}
			}
			l, err := local.ListenUnix(socket) // closing it removes the socket
			if err != nil {
				return err
			}
			servers := []*http.Server{{Handler: api.Handler(opts), ReadHeaderTimeout: 10 * time.Second}}
			errs := make(chan error, 2)
			go func() { errs <- servers[0].Serve(l) }()
			mode := "reads and writes"
			if st.ReadOnly {
				mode = "read-only"
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "berth serve: listening on %s (%s)\n", socket, mode)
			if tcp != nil {
				remote := opts
				remote.Caller = func(req *http.Request) (mcpsrv.Caller, error) {
					// Read at each request: a token removed is refused at once.
					scope, ok := a.APITokenScope(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
					if !ok || !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
						return mcpsrv.Caller{}, api.ErrUnauthorized
					}
					admin := scope == app.ScopeAdmin
					return mcpsrv.Caller{Writes: scope != app.ScopeRead, Restarts: scope == app.ScopeRestart || admin, Admin: admin}, nil
				}
				srv := &http.Server{Handler: api.Handler(remote), TLSConfig: tlsConf, ReadHeaderTimeout: 10 * time.Second}
				servers = append(servers, srv)
				go func() { errs <- srv.ServeTLS(tcp, "", "") }()
				fmt.Fprintf(cmd.ErrOrStderr(), "berth serve: listening on https://%s (TLS, tokens; certificate sha256 %s)\n", tcp.Addr(), print)
				if ts, _ := a.ListAPITokens(); len(ts) == 0 {
					fmt.Fprintln(cmd.ErrOrStderr(), "berth serve: there are no tokens, so every request there is refused (berth serve token add <name>)")
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			refreshed := make(chan struct{})
			if st.ReadOnly {
				close(refreshed)
			} else {
				// Supervised processes' placement tokens (#216), kept fresh while this serves.
				go func() {
					defer close(refreshed)
					(&app.PlacementRefresher{}).Run(ctx, func() *app.App { return appFor(cmd) }, cmd.ErrOrStderr())
				}()
			}
			select {
			case <-ctx.Done():
			case err = <-errs:
			}
			stop()
			<-refreshed // its heartbeat removed: a start with placement is refused from now on
			// Requests in flight get a moment; a log follow ends with its client's context.
			end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, s := range servers {
				_ = s.Shutdown(end)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	})
	c.Flags().StringVar(&socket, "socket", "", "the Unix socket to listen on (default: $XDG_RUNTIME_DIR/berth.sock, or ~/.config/berth/berth.sock)")
	c.Flags().StringVar(&listen, "listen", "", "also listen on this TCP address (host:port), over TLS, for callers with a token")
	c.Flags().StringVar(&certFile, "tls-cert", "", "the certificate to serve TCP with (PEM; default: berth's own, self-signed)")
	c.Flags().StringVar(&keyFile, "tls-key", "", "its private key (PEM)")
	c.Flags().BoolVar(&noUI, "no-ui", false, "serve the API only, without the web dashboard (docs/guides/web.md)")
	token := &cobra.Command{Use: "token", Short: "the tokens that callers on TCP present", Example: "  " + strings.Join(examples["serve token"], "\n  ")}
	sub := func(use, short, name string, access func(*cobra.Command) *cobra.Command) {
		token.AddCommand(access(&cobra.Command{
			Use: use, Short: short, DisableFlagParsing: true, Example: "  " + strings.Join(examples["serve token "+name], "\n  "),
			Annotations: map[string]string{opKey: "serve", subKey: "token " + name},
			RunE: func(cmd *cobra.Command, args []string) error {
				return appFor(cmd).APIToken(append([]string{name}, args...))
			},
		}))
	}
	sub("add <name> [--scope read|write|restart|admin]", "make a token and print it once (only its hash is kept)", "add", writes)
	sub("ls", "the tokens: their names, scopes and dates, never the tokens", "ls", reads)
	sub("rm <name>", "remove a token: a running server refuses it at once", "rm", writes)
	c.AddCommand(token)
	return c
}

// tuiCmd is `berth tui` (#59): an interactive dashboard.
func tuiCmd() *cobra.Command {
	return reads(&cobra.Command{
		Use: "tui", Short: "an interactive dashboard for hosts and orgs", Args: cobra.NoArgs,
		Long: "A dashboard in the terminal: every org and host with its state, and a page per org with its\n" +
			"connection sheet, firewall, repos, variable names, backups and log.\n\n" +
			"It can start, stop and restart an org, allow and deny firewall entries, add, remove and sync repos,\n" +
			"take a backup, and hand the terminal to attach or a shell. Anything that restarts a container says\n" +
			"what stops and runs only after a \"y\". With --read-only it only reads. Press ? for the keys.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
				return &ops.Error{Kind: ops.KindUsage, Code: 1, Msg: "berth tui needs a terminal", Hint: "for scripts, the commands take --output json"}
			}
			st := stateFrom(cmd.Context())
			self, err := os.Executable()
			if err != nil {
				return err
			}
			global := []string{"--home", st.Home.Path}
			m := tui.New(cmd.Context(), tui.NewBackend(appMaker(st), st.ReadOnly, self, global))
			_, err = tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(cmd.Context())).Run()
			return err
		},
	})
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// appFor builds the App a command runs against: the resolved state, on the local host.
func appFor(cmd *cobra.Command) *app.App {
	st := stateFrom(cmd.Context())
	a := app.New(st, host.WithEngine(local.New(), st.Engine), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), os.Getenv)
	a.OpenTTY = local.OpenTTY
	a.DefaultBind = st.Bind
	a.Self, _ = os.Executable()
	a.Invoked = invokedPath()
	a.Output = outputFrom(cmd.Context())
	a.Upgrader = newUpgrader()
	if h := progressFrom(cmd.Context()); h != nil && h.op != "" {
		// The operation's own output, and that of the commands it runs, becomes events on stdout.
		if h.p == nil {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetEscapeHTML(false)
			h.p = ops.NewProgress(func(e ops.Event) { _ = enc.Encode(e) }, h.op, h.org)
		}
		a.Progress, a.Output = h.p, app.OutputText
		a.Stdout, a.Stderr = h.p.Writer("stdout"), h.p.Writer("stderr")
	}
	return a
}

// invokedPath is the path berth was run as, without resolving symlinks: os.Args[0] as given if it
// has a slash (made absolute), else where PATH finds it. "" if that fails.
func invokedPath() string {
	p := os.Args[0]
	if !strings.Contains(p, "/") {
		found, err := exec.LookPath(p)
		if err != nil {
			return ""
		}
		p = found
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	return abs
}

// secretsCmd is `berth secrets migrate <org> [--no-backup]` (#37).
func secretsCmd() *cobra.Command {
	c := &cobra.Command{Use: "secrets", Short: "where an org keeps its tokens and custom variables"}
	c.AddCommand(writes(&cobra.Command{
		Use:   "migrate <org> [--no-backup]",
		Short: "move an org's tokens and custom variables out of org.env into files (backup first; restarts nothing)",
		Long: "Moves the org's tokens (CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY, GH_TOKEN) and its custom variables\n" +
			"from org.env into one file each (0600) under the org's config/secrets/env, so docker inspect can't show\n" +
			"them. A backup is taken first. Nothing restarts: the org's next restart takes the values from the files.",
		DisableFlagParsing: true,
		ValidArgsFunction:  completeArgs(orgArg),
		RunE:               localOnly("secrets migrate", nthArg(0), func(cmd *cobra.Command, args []string) error { return appFor(cmd).SecretsMigrate(cmd.Context(), args) }),
	}))
	return c
}

// hostCmd is `berth host add|ls|rm|rotate-access` (#44).
func hostCmd() *cobra.Command {
	c := &cobra.Command{Use: "host", Short: "the hosts berth manages: this machine and others over SSH"}
	c.AddCommand(
		writes(&cobra.Command{
			Use:   "add <name> <[user@]host[:port]> [--home <dir>] [--identity <key file>] [--fingerprint SHA256:…] [--accept-new-host-key] [--jump <[user@]host[:port]> [--jump-fingerprint SHA256:…]]",
			Short: "register a host: pin its SSH key, check Docker, and give berth its own key there",
			Long: "Connects with your own SSH access (ssh-agent, or --identity), pins the host's key in berth's known_hosts\n" +
				"(asking you to confirm its fingerprint, or taking --fingerprint), checks Docker and compose, then adds a key\n" +
				"of berth's own to the host's authorized_keys and records the host. --home is the state root there\n" +
				"(default ~/.local/share/berth). Nothing on the host is started or restarted.\n\n" +
				"--jump reaches the host through a jump host (bastion), as ssh -J does: its key is pinned the same way\n" +
				"(or --jump-fingerprint), and berth's key goes in its authorized_keys too, allowed only to forward to\n" +
				"this host. berth changes that line with your own access there (ssh-agent, or --identity).",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostAdd(cmd.Context(), args) },
		}),
		reads(&cobra.Command{
			Use:   "ls",
			Short: "each host: reachable, its Docker version and its number of orgs",
			Args:  cobra.NoArgs,
			RunE:  func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostLs(cmd.Context(), args) },
		}),
		writes(&cobra.Command{
			Use:                "rm <name> [--force] [--identity <key file for its jump host>]",
			Short:              "forget a host and revoke berth's key there (refused while it has orgs, unless --force)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostRm(cmd.Context(), args) },
		}),
		writes(&cobra.Command{
			Use:   "create <name> --provider hetzner [--size cax21] [--region fsn1] [--image ubuntu-24.04] [--home <dir>] [--bind <mode>]",
			Short: "create a VM at a cloud provider and register it: nothing open to the internet, reached over Tailscale",
			Long: "Creates a server at Hetzner Cloud behind a firewall that lets nothing in, has it install Docker and\n" +
				"join your tailnet, and registers it as host add does. berth makes the server's ssh host key itself and\n" +
				"pins it before the first connection. Everything it creates is labelled (berth.managed, berth.host).\n\n" +
				"From the environment, never the command line: HCLOUD_TOKEN (the project's API token) and\n" +
				"BERTH_TAILSCALE_AUTHKEY (a single-use, tagged auth key). This machine must be on the tailnet.\n" +
				"A failure at any step removes what was created.",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostCreate(cmd.Context(), args) },
		}),
		writes(&cobra.Command{
			Use:                "destroy <name> [--force]",
			Short:              "delete a host berth created, and forget it (refused while it has orgs, unless --force)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostDestroy(cmd.Context(), args) },
		}),
		reads(&cobra.Command{
			Use:                "reconcile [--prune]",
			Short:              "what berth created at the provider, against the registry (--prune deletes what belongs to no host)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostReconcile(cmd.Context(), args) },
		}),
		reads(&cobra.Command{
			Use:                "guard <name> [on|off|status]",
			Short:              "the host guard: org containers can't reach the host or cloud metadata (on at host add; restarts nothing)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).HostGuard(cmd.Context(), args) },
		}),
		writes(&cobra.Command{
			Use:                "rotate-access <name> [--identity <key file for its jump host>]",
			Short:              "replace berth's key on a host (the old one goes only once the new one works)",
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				return appFor(cmd).HostRotateAccess(cmd.Context(), args)
			},
		}),
	)
	return c
}

// onOrg runs fn with the App for the org argument pick chooses: org@host acts on that registered
// host (#45), with the bare org in its place; a bare org, or org@local, stays on this machine.
// pick returns -1 when there's no org argument.
func onOrg(pick func([]string) int, fn func(a *app.App, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return onOrgV(pick, nil, fn)
}

// onOrgV is onOrg for a command with verbs of its own after the org (fw <org> allow …): with a
// default org (berth use, #55) and the org left out, the default goes in its place. "Left out" is
// app.OrgMissing: a mistyped org is an error, never replaced by the default.
func onOrgV(pick func([]string) int, verbs []string, fn func(a *app.App, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return orgArgs(pick, verbs, true, fn)
}

func orgArgs(pick func([]string) int, verbs []string, useContext bool, fn func(a *app.App, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		a := appFor(cmd)
		i := pick(args)
		present := i >= 0 && i < len(args)
		if useContext && app.OrgMissing(arg(args, max(i, 0)), present, verbs) {
			if def := a.ContextOrg(); def != "" {
				at := min(max(i, 0), len(args))
				args = slices.Insert(slices.Clone(args), at, def)
				i, present = at, true
				fmt.Fprint(cmd.ErrOrStderr(), ops.Respell(fmt.Sprintf("(%s, the default org: berth use)\n", def)))
			}
		}
		if !present {
			return fn(a, cmd, args)
		}
		b, o, done, err := a.At(cmd.Context(), args[i])
		if err != nil {
			return err
		}
		defer done()
		args = slices.Clone(args)
		args[i] = o
		if handled, err := throughHostAPI(cmd, b, args); handled {
			return err
		}
		return fn(b, cmd, args)
	}
}

// onOrgs is onOrg for commands naming several orgs (whoami): they must all be on one host.
func onOrgs(fn func(a *app.App, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		host, bare := "", make([]string, len(args))
		for i, x := range args {
			o, h := app.SplitAddress(x)
			if h == "local" {
				h = ""
			}
			if i > 0 && h != host {
				return fmt.Errorf("%s: name orgs on one host at a time", cmd.Name())
			}
			host, bare[i] = h, o
		}
		if host == "" {
			return fn(appFor(cmd), cmd, bare)
		}
		a, _, done, err := appFor(cmd).At(cmd.Context(), "@"+host)
		if err != nil {
			return err
		}
		defer done()
		return fn(a, cmd, bare)
	}
}

// localOnly refuses org@host addresses (at the positions pick chooses) for commands that can't act
// on another host yet: they read the operator's backup key or write the operator's files.
func localOnly(name string, pick func([]string) int, run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		check := args
		if i := pick(args); i >= 0 {
			check = []string{arg(args, i)}
		}
		if err := app.RefuseRemote(name, check...); err != nil {
			return err
		}
		return run(cmd, args)
	}
}

// fwVerbs are fw's subcommands, which can't be taken for an org.
var fwVerbs = []string{"show", "allow", "add", "deny", "remove", "rm", "on", "off", "edit", "reload", "presets", "test", "mirror", "asks", "answer"}

// pkgVerbs are pkg's subcommands, which can't be taken for an org.
var pkgVerbs = []string{"ls", "list", "add", "rm", "remove", "presets", "build"}

// mountVerbs are mount's subcommands, which can't be taken for an org.
var mountVerbs = []string{"ls", "list", "add", "rm", "remove"}

// toolVerbs are tool's subcommands, which can't be taken for an org.
var toolVerbs = []string{"ls", "list", "set", "rm", "remove"}

// procVerbs are proc's subcommands, which can't be taken for an org.
var procVerbs = []string{"ls", "list", "start", "show", "stop", "logs"}

// nthArg picks the nth argument; allArgs picks none, meaning every argument (localOnly).
func nthArg(n int) func([]string) int { return func([]string) int { return n } }

func allArgs([]string) int { return -1 }

// firstNonFlag picks the first argument that isn't a flag (up acme --take-lease, up --take-lease acme).
func firstNonFlag(args []string) int {
	return slices.IndexFunc(args, func(x string) bool { return !strings.HasPrefix(x, "-") })
}

// tokenOrg picks token's org: its last argument that isn't one of its flags, as Token reads it.
func tokenOrg(args []string) int {
	i := -1
	for j, x := range args {
		if x != "--paste" && x != "--no-restart" {
			i = j
		}
	}
	return i
}

// useCmd is `berth use [<org>[@host]] | --clear` (#55).
func useCmd() *cobra.Command {
	return reads(&cobra.Command{
		Use:   "use [<org>[@host]] | --clear",
		Short: "a default org, for org commands that leave it out (berth up, berth fw show, …)",
		Long: "Saves a default org (on this machine, or on a registered host). Org commands take it when their org is\n" +
			"left out: berth up, berth fw show, berth repo add owner/repo. A mistyped org is an error, never replaced by the\n" +
			"default. With no argument, shows it.",
		DisableFlagParsing: true,
		ValidArgsFunction:  completeArgs(orgArg),
		RunE:               func(cmd *cobra.Command, args []string) error { return appFor(cmd).Use(cmd.Context(), args) },
	})
}

// arg is ccenv's "${n:-}": the nth positional argument, or "". Like ccenv, extra arguments are
// ignored (the commands take cobra.ArbitraryArgs).
func arg(args []string, n int) string {
	if n < len(args) {
		return args[n]
	}
	return ""
}

// rest is the arguments from the nth on (nil if there are none).
func rest(args []string, n int) []string {
	if n < len(args) {
		return args[n:]
	}
	return nil
}

func addCommands(root *cobra.Command) {
	// repo and clone parse their own arguments, as ccenv does: the same messages, and flags only
	// where ccenv takes them (audit's --quiet and rm's --delete right after the org).
	repo := reads(&cobra.Command{
		Use: "repo <add|new|publish|ls|rm|adopt|sync|audit|policy|checkouts> <org> ...", Short: "the repos allowed in an org's /workspace", DisableFlagParsing: true,
		ValidArgsFunction: completeArgs(repoSubsShown, orgArg, nil),
		RunE: onOrgV(nthArg(1), nil, func(a *app.App, cmd *cobra.Command, args []string) error {
			return a.Repo(cmd.Context(), arg(args, 0), arg(args, 1), rest(args, 2))
		}),
	})
	clone := writes(&cobra.Command{
		Use: "clone <org> <owner/repo|url> [--dir d] [--branch b] [--no-clone]", Short: "register a repo and clone it (repo add)", DisableFlagParsing: true,
		ValidArgsFunction: completeArgs(orgArg),
		RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
			return a.Repo(cmd.Context(), "add", arg(args, 0), rest(args, 1))
		}),
	})
	org1 := completeArgs(orgArg)
	one := func(use, short string, run func(*app.App, *cobra.Command, string) error) *cobra.Command {
		return writes(&cobra.Command{
			Use: use, Short: short, Args: cobra.ArbitraryArgs, ValidArgsFunction: org1,
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error { return run(a, cmd, arg(args, 0)) }),
		})
	}
	// up and restart start the org, so they honour its active-host lease (#47); --take-lease moves
	// it here, stopping the copy on the old host first. Other arguments are ignored, as ccenv does.
	leased := func(use, short string, run func(*app.App, *cobra.Command, string) error) *cobra.Command {
		return writes(&cobra.Command{
			Use: use, Short: short, DisableFlagParsing: true, ValidArgsFunction: org1,
			RunE: onOrg(firstNonFlag, func(a *app.App, cmd *cobra.Command, args []string) error {
				a.TakeLease = slices.Contains(args, "--take-lease")
				return run(a, cmd, arg(slices.DeleteFunc(slices.Clone(args), func(x string) bool { return x == "--take-lease" }), 0))
			}),
		})
	}
	// claude and run pass their arguments straight to claude, flags included, so cobra doesn't parse
	// them. Global flags go before the command (berth --read-only claude acme …); the root's
	// TraverseChildren makes sure those are parsed rather than handed to claude.
	passthrough := func(use, short string, run func(*app.App, *cobra.Command, string, []string) error) *cobra.Command {
		return passesArgsOn(writes(&cobra.Command{
			Use: use, Short: short, DisableFlagParsing: true, ValidArgsFunction: org1,
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				var rest []string
				if len(args) > 1 {
					rest = args[1:]
				}
				return run(a, cmd, arg(args, 0), rest)
			}),
		}))
	}
	root.AddCommand(
		// init and env parse their own arguments, as ccenv does: the same messages, and env's
		// --no-restart only as the 4th argument.
		writes(&cobra.Command{
			Use: "init <org> [--name N --email E] [--profile FILE] [--credentials mediated]", Short: "scaffold a new org (berth's own: MANAGER=berth)", DisableFlagParsing: true,
			RunE: orgArgs(nthArg(0), nil, false, func(a *app.App, cmd *cobra.Command, args []string) error { return a.Init(cmd.Context(), args) }),
		}),
		reads(&cobra.Command{
			Use: "env <org> [ls | set KEY | unset KEY | accept [KEY...]] [--no-restart]", Short: "custom env vars for the container", DisableFlagParsing: true,
			Long: "Custom variables (API keys) for an org's sessions. set reads the value hidden, or from stdin.\n\n" +
				"accept takes secrets typed inside the org instead: in the org's terminal, `berth-secret-drop KEY`\n" +
				"reads the value hidden and leaves a one-time drop; `berth env <org> accept` then stores what is\n" +
				"waiting (accept --list shows the names, accept KEY takes one). The value is never typed on the host.",
			ValidArgsFunction: completeArgs(orgArg, []string{"ls", "set", "unset", "accept"}),
			RunE:              onOrgV(nthArg(0), []string{"ls", "list", "set", "unset", "rm", "accept"}, func(a *app.App, cmd *cobra.Command, args []string) error { return a.Env(cmd.Context(), args) }),
		}),
		reads(&cobra.Command{
			Use: "credentials <org> [stored|mediated]", Short: "whether the container gets the org's credentials, or none", Args: cobra.MaximumNArgs(2),
			Long: "An org's credentials are stored (the default) or mediated: something outside the container does\n" +
				"what needs a credential, and the container gets no credential store (the Claude config folder,\n" +
				"/home/node/.config, the git and sshd key folders, the secrets folder) and no credential variable.\n" +
				"Without a mode, shows it. A change applies at the org's next up or restart: nothing is restarted.",
			ValidArgsFunction: completeArgs(orgArg, app.CredentialsModes),
			RunE: onOrgV(nthArg(0), app.CredentialsModes, func(a *app.App, cmd *cobra.Command, args []string) error {
				var rest []string
				if len(args) > 1 {
					rest = args[1:]
				}
				return a.Credentials(cmd.Context(), arg(args, 0), rest)
			}),
		}),
		reads(&cobra.Command{
			Use: "password <org> [show|rotate]", Short: "browser-terminal password", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(orgArg, []string{"show", "rotate"}),
			RunE: onOrgV(nthArg(0), []string{"show", "rotate"}, func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Password(cmd.Context(), arg(args, 0), arg(args, 1))
			}),
		}),
		reads(&cobra.Command{
			Use: "remote <org> [status|logs|restart]", Short: "the Remote Control service", Args: cobra.ArbitraryArgs, DisableFlagParsing: true,
			ValidArgsFunction: completeArgs(orgArg, []string{"status", "logs", "restart"}),
			RunE: onOrgV(nthArg(0), []string{"status", "logs", "restart"}, func(a *app.App, cmd *cobra.Command, args []string) error {
				var flags []string
				if len(args) > 2 {
					flags = args[2:]
				}
				return a.Remote(cmd.Context(), arg(args, 0), arg(args, 1), flags...)
			}),
		}),
		// The sign-in commands parse their arguments as ccenv does (--paste/--no-restart anywhere for
		// token; --all/--force only as the second argument).
		writes(&cobra.Command{
			Use: "token <org> [--paste] [--no-restart]", Short: "the 1-year token (claude setup-token in the container)", DisableFlagParsing: true,
			ValidArgsFunction: org1,
			RunE:              onOrg(tokenOrg, func(a *app.App, cmd *cobra.Command, args []string) error { return a.Token(cmd.Context(), args) }),
		}),
		one("auth <org>", "sign an org in: token, then the Remote Control login", func(a *app.App, c *cobra.Command, o string) error { return a.Auth(c.Context(), o) }),
		one("login <org>", "the full login that enables claude.ai/code (Remote Control)", func(a *app.App, c *cobra.Command, o string) error { return a.Login(c.Context(), o) }),
		writes(&cobra.Command{
			Use: "logout <org> [--all]", Short: "remove the Remote Control login (--all: the token too)", DisableFlagParsing: true,
			ValidArgsFunction: org1,
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Logout(cmd.Context(), arg(args, 0), arg(args, 1))
			}),
		}),
		writes(&cobra.Command{
			Use: "gh-login <org> [--force]", Short: "sign the gh CLI in inside the container", DisableFlagParsing: true,
			ValidArgsFunction: org1,
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.GhLogin(cmd.Context(), arg(args, 0), arg(args, 1))
			}),
		}),
		leased("up <org> [--take-lease]", "build if needed and (re)create the container", func(a *app.App, c *cobra.Command, o string) error { return a.Up(c.Context(), o) }),
		writes(&cobra.Command{
			Use:   "upgrade [--version vX.Y.Z] | --rollback",
			Short: "install a verified release and switch to it (the previous one stays; restarts nothing)", DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error { return appFor(cmd).Upgrade(cmd.Context(), args) },
		}),
		reads(&cobra.Command{
			Use:   "service <install [--listen ADDR] | uninstall | status | logs [-f]> [--system]",
			Short: "berth serve as a service of yours: at login, without starting it by hand", DisableFlagParsing: true,
			Long: "Installs `berth serve` (the API, docs/api.md) as a service of your user: a systemd user unit on\n" +
				"Linux, a launchd agent on macOS. It starts now and at each login, restarts if it stops, and runs\n" +
				"berth through the path you ran this as, so an upgrade keeps it working.\n\n" +
				"--system (Linux, with sudo) installs it for the whole machine instead: a system unit that starts at\n" +
				"boot and runs as the account that ran sudo, with that account's state root and config.\n\n" +
				"With it running, `berth --via-daemon` and MCP over HTTP have a server to talk to, and so does a\n" +
				"berth elsewhere that has this machine as a registered host.",
			ValidArgsFunction: completeArgs([]string{"install", "uninstall", "status", "logs"}),
			RunE:              func(cmd *cobra.Command, args []string) error { return appFor(cmd).Service(cmd.Context(), args) },
		}),
		mcpCmd(),
		tuiCmd(),
		uiCmd(),
		serveCmd(),
		reads(&cobra.Command{
			Use: "image-tag", Short: "the image tag this berth uses", Hidden: true, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return appFor(cmd).ImageTag() },
		}),
		writes(&cobra.Command{
			Use: "pull", Short: "get the released image now, so restarts don't wait for it (restarts nothing)", Args: cobra.NoArgs,
			ValidArgsFunction: completeArgs(),
			RunE:              func(cmd *cobra.Command, _ []string) error { return appFor(cmd).Pull(cmd.Context()) },
		}),
		passesArgsOn(writes(&cobra.Command{
			Use: "build [docker-build-args...]", Short: "rebuild berth's image (updates Claude Code)", DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error { return appFor(cmd).Build(cmd.Context(), args) },
		})),
		one("down <org>", "stop the container", func(a *app.App, c *cobra.Command, o string) error { return a.Down(c.Context(), o) }),
		leased("restart <org> [--take-lease]", "recreate the container", func(a *app.App, c *cobra.Command, o string) error { return a.Restart(c.Context(), o) }),
		one("attach <org>", "attach to the shared tmux session", func(a *app.App, c *cobra.Command, o string) error { return a.Attach(c.Context(), o) }),
		one("shell <org>", "bash inside the container", func(a *app.App, c *cobra.Command, o string) error { return a.Shell(c.Context(), o) }),
		passthrough("claude <org> [--cwd DIR] [--env K=V]... [--] [args...]", "interactive claude in /workspace (or --cwd)", func(a *app.App, c *cobra.Command, o string, rest []string) error {
			return a.Claude(c.Context(), o, rest)
		}),
		passthrough("run <org> \"<prompt>\" [args...]", "headless claude -p", func(a *app.App, c *cobra.Command, o string, rest []string) error {
			return a.Run(c.Context(), o, rest)
		}),
		passthrough("exec <org> [--cwd DIR] [--env K=V]... -- <command> [args...]", "run a command in the container as node (for tools)", func(a *app.App, c *cobra.Command, o string, rest []string) error {
			return a.Exec(c.Context(), o, rest)
		}),
	)
	root.AddCommand(
		// backup parses its own arguments, as ccenv does. It writes (backup files, and containers run)
		// but never changes the org, so an org named explicitly can be either tool's.
		writes(&cobra.Command{
			Use:   "backup <org>...|--all [--plan] [-o file|dir|-] [--passphrase | -r <key> | --no-encrypt] [--keep N]",
			Short: "encrypted backup of orgs (age key, recipients, or a gpg passphrase)", DisableFlagParsing: true,
			ValidArgsFunction: completeBackup,
			RunE:              localOnly("backup", allArgs, func(cmd *cobra.Command, args []string) error { return appFor(cmd).Backup(cmd.Context(), args) }),
		}),
		writes(&cobra.Command{
			Use: "keygen", Short: "create the age key backups encrypt to (no prompts; good for cron)", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(),
			RunE:              func(cmd *cobra.Command, _ []string) error { return appFor(cmd).Keygen(cmd.Context()) },
		}),
		writes(&cobra.Command{
			Use:   "install [bin-dir] [--alias NAME]",
			Short: "link berth onto PATH (default ~/.local/bin) with bash completion; --alias ccenv at cutover", DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				return appFor(cmd).Install(cmd.Context(), args, func(name string) ([]byte, error) { return bashCompletion(root, name) })
			},
		}),
		reads(&cobra.Command{
			Use:   "parity-check [--legacy PATH] [org...]",
			Short: "compare every read command under ccenv and berth --read-only on this state root (pre-cutover)", DisableFlagParsing: true,
			ValidArgsFunction: completeOrgs,
			RunE:              localOnly("parity-check", allArgs, func(cmd *cobra.Command, args []string) error { return appFor(cmd).ParityCheck(cmd.Context(), args) }),
		}),
		writes(&cobra.Command{
			Use: "takeover <org>", Short: "cutover: make a ccenv org berth's (MANAGER=berth); restarts nothing", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(orgArg),
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Takeover(cmd.Context(), arg(args, 0))
			}),
		}),
		writes(&cobra.Command{
			Use: "destroy <org> [--yes] [--keep-backups]", Short: "offboard: remove the org, its container, history, secrets and backups", DisableFlagParsing: true,
			ValidArgsFunction: completeArgs(orgArg),
			// No default org (berth use): destroy only acts on an org named on its command line.
			RunE: orgArgs(nthArg(0), nil, false, func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Destroy(cmd.Context(), args)
			}),
		}),
		writes(&cobra.Command{
			Use: "handback <org>", Short: "undo takeover: MANAGER=ccenv again; restarts nothing", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(orgArg),
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Handback(cmd.Context(), arg(args, 0))
			}),
		}),
		secretsCmd(),
		hostCmd(),
		useCmd(),
		// restore and migrate parse their own arguments, as ccenv does.
		writes(&cobra.Command{
			Use:   "restore <file|-> [--as name] [--identity|-i key] [--force] [--no-start] [--no-rehydrate]",
			Short: "restore an org from a backup (the restored org is berth's)", DisableFlagParsing: true,
			RunE: localOnly("restore", allArgs, func(cmd *cobra.Command, args []string) error { return appFor(cmd).Restore(cmd.Context(), args) }),
		}),
		one("rehydrate <org>", "reinstall what backups skip: repos, mise toolchains, dependencies", func(a *app.App, c *cobra.Command, o string) error {
			return a.Rehydrate(c.Context(), o)
		}),
		writes(&cobra.Command{
			Use:   "migrate <org>[@host] <host> [--as name] [--yes|--no-switch] | <org> <[user@]host> [--as name] [--remote-dir dir]",
			Short: "move an org to a registered host (rehearsal, then an announced switch), or stream it to berth over ssh", DisableFlagParsing: true,
			ValidArgsFunction: completeArgs(orgArg),
			RunE:              onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error { return a.Migrate(cmd.Context(), args) }),
		}),
		// schedule parses its own arguments, as ccenv does; status reads, the rest write.
		reads(&cobra.Command{
			Use:   "schedule [--at HH:MM] [--keep N] [-o dir] | status | run | off  [--host <name>]",
			Short: "nightly backup --all (systemd user timer berth-backup, or cron)", DisableFlagParsing: true,
			ValidArgsFunction: completeArgs([]string{"status", "run", "off", "--at", "--keep", "-o"}),
			RunE:              func(cmd *cobra.Command, args []string) error { return appFor(cmd).Schedule(cmd.Context(), args) },
		}),
		repo,
		clone,
		completionCmd(root),
		reads(&cobra.Command{
			Use: "ls", Short: "all orgs and their state", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(),
			RunE:              func(cmd *cobra.Command, _ []string) error { return appFor(cmd).Ls(cmd.Context()) },
		}),
		reads(&cobra.Command{
			Use: "whoami [org...]", Short: "which Claude account each org is signed in with", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeOrgs,
			RunE:              onOrgs(func(a *app.App, cmd *cobra.Command, args []string) error { return a.Whoami(cmd.Context(), args) }),
		}),
		reads(&cobra.Command{
			Use: "logs <org>", Short: "follow the container's logs", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(orgArg),
			RunE:              onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error { return a.Logs(cmd.Context(), arg(args, 0)) }),
		}),
		reads(&cobra.Command{
			Use: "fw <org> [show|allow|deny|on|off|edit|reload|presets|test|mirror] [entries...]", Short: "the egress allowlist (changes apply live)",
			DisableFlagParsing: true, // entries are positional, as in ccenv
			ValidArgsFunction:  completeFw,
			RunE: onOrgV(nthArg(0), fwVerbs, func(a *app.App, cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return a.Fw(cmd.Context(), "", nil)
				}
				return a.Fw(cmd.Context(), args[0], args[1:])
			}),
		}),
		reads(&cobra.Command{
			Use: "pkg <org> [ls|add|rm|presets|build] [packages...]", Short: "system packages in the org's image (applied at its next restart)",
			Long: "The Debian packages an org's projects need and berth's image doesn't have (a browser's libraries, say).\n" +
				"berth builds an image for that org on top of its own, with them installed, and runs the org on it:\n" +
				"they survive every recreate, and the org's firewall needs no Debian mirror. add and rm build the\n" +
				"image at once (--no-build: at the org's next start). The running container isn't touched: the new\n" +
				"image applies at the org's next restart.",
			DisableFlagParsing: true, // packages are positional, as fw's entries are
			ValidArgsFunction:  completePkg,
			RunE: onOrgV(nthArg(0), pkgVerbs, func(a *app.App, cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return a.Pkg(cmd.Context(), "", nil)
				}
				return a.Pkg(cmd.Context(), args[0], args[1:])
			}),
		}),
		reads(&cobra.Command{
			Use: "mount <org> [ls|add|rm] [name socket target]", Short: "Unix sockets from the host in an org's container (applied at its next restart)",
			Long: "A Unix socket on the org's host, in its container under /run/berth-mounts/: for a program in the org\n" +
				"that talks to a daemon outside it. The socket must be berth's user's own, in a directory of its own that\n" +
				"nobody else may write to; that directory is what is mounted, so a daemon that makes its socket again is\n" +
				"seen at once. The list is saved and checked again at every start; the running container isn't touched:\n" +
				"a change applies at the org's next up or restart.",
			DisableFlagParsing: true,
			ValidArgsFunction:  completeMount,
			RunE: onOrgV(nthArg(0), mountVerbs, func(a *app.App, cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return a.Mount(cmd.Context(), "", nil)
				}
				return a.Mount(cmd.Context(), args[0], args[1:])
			}),
		}),
		reads(&cobra.Command{
			Use: "proc <org> [ls|start|show|stop|logs] [name] [-- command...]", Short: "long-lived processes in an org's container, supervised there",
			Long: "A named process in a running org's container, as its user (never root), inside its firewall: for a\n" +
				"program that should keep running there. berth starts it and a supervisor in the container keeps it\n" +
				"running (restart on-failure, with a capped backoff, or never); it outlives berth, and ends with the\n" +
				"container: an up, restart or down ends it, and nothing starts it again until it is started again.\n" +
				"Its variables are shown by name only, and their values are never on the command line: --env NAME\n" +
				"reads NAME's value from stdin (NAME=value lines, or the value alone for one --env), and\n" +
				"--env-file PATH reads NAME=value lines. --placement gives it a placement token, a proof of the org's\n" +
				"container it runs in, at the path BERTH_PLACEMENT_FILE names; it needs a berth serve to keep it fresh.",
			DisableFlagParsing: true,
			ValidArgsFunction:  completeProc,
			RunE: onOrgV(nthArg(0), procVerbs, func(a *app.App, cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return a.Proc(cmd.Context(), "", nil)
				}
				return a.Proc(cmd.Context(), args[0], args[1:])
			}),
		}),
		reads(&cobra.Command{
			Use: "placement keys", Short: "the public keys that verify supervised processes' placement tokens",
			Long: "A supervised process gets a short-lived token, signed by a key berth keeps on this machine and in no\n" +
				"container, that says which org's container it runs in (docs/api.md, placement proofs). These are the\n" +
				"public keys to verify one with: the one signing, and older ones until their last token has expired.",
			Args: cobra.MaximumNArgs(1), ValidArgs: []string{"keys"},
			RunE: func(cmd *cobra.Command, args []string) error {
				return appFor(cmd).Placement(cmd.Context(), args)
			},
		}),
		reads(&cobra.Command{
			Use: "tool <org> [ls|set|rm] [name source version]", Short: "tools pinned to one exact version, installed at an org's start",
			Long: "One exact version of a tool, installed with the image's mise when the org starts, so a program in it\n" +
				"matches what talks to it from outside. The source is a mise backend whose downloads mise verifies\n" +
				"(github:owner/repo or aqua:owner/repo); mise installs it with its checks on (attestations, provenance,\n" +
				"signatures, checksums), and an up or restart waits for it and fails if it didn't install. The running\n" +
				"container isn't touched: a change applies at the org's next up or restart.",
			DisableFlagParsing: true,
			ValidArgsFunction:  completeTool,
			RunE: onOrgV(nthArg(0), toolVerbs, func(a *app.App, cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return a.Tool(cmd.Context(), "", nil)
				}
				return a.Tool(cmd.Context(), args[0], args[1:])
			}),
		}),
		reads(&cobra.Command{
			Use: "connect <org>[@host]", Short: "an SSH tunnel to an org on a registered host: its SSH and browser terminal on 127.0.0.1 here",
			Args: cobra.ArbitraryArgs, ValidArgsFunction: completeArgs(orgArg),
			RunE: onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error {
				return a.Connect(cmd.Context(), arg(args, 0))
			}),
		}),
		reads(&cobra.Command{
			Use: "info <org>", Short: "every way to connect", Args: cobra.ArbitraryArgs,
			ValidArgsFunction: completeArgs(orgArg),
			RunE:              onOrg(nthArg(0), func(a *app.App, cmd *cobra.Command, args []string) error { return a.Info(cmd.Context(), arg(args, 0)) }),
		}),
	)
}
