package openmeter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// SetDNS makes notInCluster read conf as the resolver config and look names
// up with lookup, until t ends.
func SetDNS(t *testing.T, conf string, lookup func(context.Context, string) ([]string, error)) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(p, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	oldConf, oldLookup := resolvConf, lookupHost
	resolvConf, lookupHost = p, lookup
	t.Cleanup(func() { resolvConf, lookupHost = oldConf, oldLookup })
}
