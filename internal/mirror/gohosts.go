package mirror

// DefaultGoHosts are the hosts whose modules the mirror asks the Go proxy for. The proxy fetches a
// module from whatever host its path names, so an unlisted name in a module path would carry data
// to that host (the proxy asks it for the module). These are the code forges and the widely used
// vanity domains. The owner adds others with mirror_go_hosts in berth's config.yaml.
var DefaultGoHosts = []string{
	// Forges.
	"github.com", "gitlab.com", "bitbucket.org", "codeberg.org", "gitea.com", "gitee.com", "git.sr.ht",
	"dev.azure.com", "go.googlesource.com",
	// Vanity domains.
	"al.essio.dev", "bou.ke", "buf.build", "cel.dev", "cloud.google.com", "connectrpc.com", "cuelabs.dev",
	"cuelang.org", "dario.cat", "deps.dev", "entgo.io", "filippo.io", "fortio.org", "go.elastic.co",
	"go.etcd.io", "go.mau.fi", "go.mongodb.org", "go.opencensus.io", "go.opentelemetry.io",
	"go.podman.io", "go.starlark.net", "go.step.sm", "go.uber.org", "go.yaml.in", "go4.org",
	"gocloud.dev", "golang.org", "golang.zx2c4.com", "gonum.org", "google.golang.org", "gopkg.in",
	"gorm.io", "gotest.tools", "gvisor.dev", "helm.sh", "honnef.co", "howett.net", "inet.af",
	"istio.io", "k8s.io", "knative.dev", "lukechampine.com", "maunium.net", "modernc.org", "mvdan.cc",
	"nhooyr.io", "oras.land", "pault.ag", "rsc.io", "sigs.k8s.io", "software.sslmate.com", "storj.io",
	"tailscale.com",
}
