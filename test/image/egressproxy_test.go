package image

import (
	"os/exec"
	"testing"
)

// TestEgressProxy runs image/berth-egress-proxy on real sockets (egress_proxy.test.js, node's own
// test runner): what its policy allows, the server name check, Encrypted Client Hello, private
// addresses, and what is logged for the owner's asks. Nothing leaves the machine.
func TestEgressProxy(t *testing.T) {
	for _, tool := range []string{"node", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	out, err := exec.Command("node", "--test", "--test-timeout=60000", "egress_proxy.test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
