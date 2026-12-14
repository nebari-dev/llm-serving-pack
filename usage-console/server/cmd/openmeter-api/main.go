// Command openmeter-api serves the usage API read-only from OpenMeter, under
// /api/v1/<tenant>/. The pack's web app (frontend/) holds the usage pages and
// calls this API through the key-manager. The openmeter subchart's setup Jobs
// run openmeter-setup (openmeter-setup/), not this command.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	omURL := flag.String("openmeter-url", cmp.Or(os.Getenv("OPENMETER_URL"), "http://localhost:8888"), "OpenMeter's API ($OPENMETER_URL); its token, if any, is $OPENMETER_TOKEN")
	issuer := flag.String("oidc-issuer-url", os.Getenv("OIDC_ISSUER_URL"), "the issuer of the access tokens the gateway forwards ($OIDC_ISSUER_URL); required unless -dev")
	discovery := flag.String("oidc-discovery-url", os.Getenv("OIDC_DISCOVERY_URL"), "where to read the issuer's discovery document and keys, if not the issuer URL ($OIDC_DISCOVERY_URL)")
	keys := flag.String("oidc-keys-url", os.Getenv("OIDC_KEYS_URL"), "the issuer's JWKS URL, when it is not the one the discovery document names, such as an in-cluster Keycloak address ($OIDC_KEYS_URL); set, the discovery document is not read")
	clientID := flag.String("oidc-client-id", os.Getenv("OIDC_CLIENT_ID"), "the client the tokens must be issued to ($OIDC_CLIENT_ID); required with -oidc-issuer-url")
	otherClients := flag.String("oidc-other-client-ids", os.Getenv("OIDC_OTHER_CLIENT_IDS"), "comma-separated further clients whose tokens are accepted as -oidc-client-id's are ($OIDC_OTHER_CLIENT_IDS): the pack's web app calls this API with tokens issued to its own client")
	groups := flag.String("oidc-groups", os.Getenv("OIDC_GROUPS"), "comma-separated Keycloak groups whose members may use the console ($OIDC_GROUPS); empty: every signed-in person")
	dev := flag.Bool("dev", os.Getenv("CONSOLE_DEV_MODE") == "true", "no sign-in: every caller is the same viewer ($CONSOLE_DEV_MODE=true); for a dev cluster only")
	tagDims := flag.Bool("tag-dimensions", os.Getenv("METERS_TAG_DIMENSIONS") == "true", "OpenMeter's meters group by surface, agent and instance ($METERS_TAG_DIMENSIONS=true, the chart's openmeter.meters.tagDimensions): offer those groupings and filters; unset, no query names them")
	flag.Parse()

	identity, stopIdentity, err := newIdentity(*issuer, *discovery, *keys, *clientID, *otherClients, *groups, *dev)
	if err != nil {
		log.Fatal(err)
	}
	defer stopIdentity()

	// The usage pages call the tenant "demo" (API_BASE in frontend/src/usage/data/catalog.ts).
	s := &openmeter.Server{Client: openmeter.NewClient(*omURL, os.Getenv("OPENMETER_TOKEN")), Tenant: "demo", Now: time.Now, Identity: identity, TagDimensions: *tagDims}
	mux := http.NewServeMux()
	mux.Handle("/api/", s.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	log.Printf("serving the console API from %s on %s (meters' tag dimensions: %t)", *omURL, *addr, *tagDims)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// newIdentity is how the console checks who is calling. The console shows
// everyone's usage, so it refuses to start without sign-in unless dev is set,
// and refuses an issuer without a client ID (any client in the realm would do).
// keys, when set, is the JWKS URL the keys are fetched from, and the
// discovery document is not read; empty, discovery names it. otherClients
// are further clients accepted as clientID is.
func newIdentity(issuer, discovery, keys, clientID, otherClients, groups string, dev bool) (openmeter.Identity, func(), error) {
	switch {
	case dev && issuer != "":
		return nil, nil, errors.New("set either -dev ($CONSOLE_DEV_MODE) or -oidc-issuer-url ($OIDC_ISSUER_URL), not both")
	case dev:
		log.Printf("sign-in: none (dev mode): every caller is the same viewer; never use this in a real deployment")
		return openmeter.DevIdentity{}, func() {}, nil
	case issuer == "":
		return nil, nil, errors.New("-oidc-issuer-url ($OIDC_ISSUER_URL) is required unless -dev ($CONSOLE_DEV_MODE=true): the console shows everyone's usage")
	case clientID == "":
		return nil, nil, errors.New("-oidc-client-id ($OIDC_CLIENT_ID) is required with -oidc-issuer-url")
	}
	discoveryURL := discovery
	if discoveryURL == "" {
		discoveryURL = issuer
	}
	others := commaList(otherClients)
	v := oidc.New(oidc.Config{KeysURL: keys, DiscoveryURL: discoveryURL, Issuer: issuer, ClientID: clientID, AcceptAudience: true, OtherClientIDs: others})
	required := commaList(groups)
	log.Printf("sign-in: tokens from %s issued to %s or %v, groups %v", issuer, clientID, others, required)
	return openmeter.GatewayIdentity{Tokens: v, Groups: required}, v.Stop, nil
}

// commaList is s's comma-separated entries, trimmed, without the empty ones.
func commaList(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}
