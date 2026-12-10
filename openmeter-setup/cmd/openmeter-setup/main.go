// Command openmeter-setup runs the openmeter subchart's setup Jobs:
//
//	openmeter-setup bootstrap -config FILE.json   set up OpenMeter's features and prices, then exit
//	openmeter-setup ensure-secret -name N -key K  create Secret N with a random password at K, unless it exists
//	openmeter-setup meters                        add the config's new groupBy keys to OpenMeter's stored meters
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nebari-dev/llm-serving-pack/openmeter-setup/internal/kubesecret"
	"github.com/nebari-dev/llm-serving-pack/openmeter-setup/internal/openmeter"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "bootstrap":
		bootstrap(os.Args[2:])
	case "ensure-secret":
		ensureSecret(os.Args[2:])
	case "meters":
		meters(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: openmeter-setup bootstrap [-config FILE.json] | ensure-secret -name NAME [-key KEY] | meters [-meters JSON]")
	os.Exit(2)
}

// ensureSecret creates a Secret with a random password in the pod's own
// namespace, once; an existing Secret is left as it is.
func ensureSecret(args []string) {
	fs := flag.NewFlagSet("ensure-secret", flag.ExitOnError)
	name := fs.String("name", "", "the Secret's name")
	key := fs.String("key", "password", "the key that holds the password")
	fs.Parse(args)
	if *name == "" {
		log.Fatal("ensure-secret: -name is required")
	}
	c, ns, err := kubesecret.InCluster()
	if err != nil {
		log.Fatalf("ensure-secret: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	created, err := c.Ensure(ctx, ns, *name, *key)
	if err != nil {
		log.Fatalf("ensure-secret: %v", err)
	}
	if created {
		log.Printf("ensure-secret: created %s/%s", ns, *name)
	} else {
		log.Printf("ensure-secret: %s/%s exists; left as it is", ns, *name)
	}
}

// bootstrap applies a BootstrapConfig, retrying while OpenMeter starts.
func bootstrap(args []string) {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	omURL := fs.String("openmeter-url", cmp.Or(os.Getenv("OPENMETER_URL"), "http://localhost:8888"), "OpenMeter's API ($OPENMETER_URL); its token, if any, is $OPENMETER_TOKEN")
	path := fs.String("config", "/etc/openmeter-setup/bootstrap.json", "the features and prices to set up")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to keep trying")
	fs.Parse(args)
	b, err := os.ReadFile(*path)
	if err != nil {
		log.Fatal(err)
	}
	var cfg openmeter.BootstrapConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		log.Fatalf("%s: %v", *path, err)
	}
	c := openmeter.NewClient(*omURL, os.Getenv("OPENMETER_TOKEN"))
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	for {
		err := openmeter.Bootstrap(ctx, c, cfg, time.Now)
		if err == nil {
			log.Printf("bootstrap: %d model resources, %d manual prices in place", len(cfg.Resources), len(cfg.Prices))
			return
		}
		log.Printf("bootstrap: %v; retrying", err)
		select {
		case <-ctx.Done():
			log.Fatalf("bootstrap: gave up after %s", *timeout)
		case <-time.After(5 * time.Second):
		}
	}
}

// meters adds the config's new groupBy keys to OpenMeter's stored meters,
// before an upgrade rolls the new config out (the chart's pre-upgrade hook).
// It exits 0 when OpenMeter's API is not installed yet (no Service), and
// also, with a warning, when the API's connection is still refused after
// retrying for most of -timeout (no endpoints: not installed yet, or the API
// down); it exits 1 when the API errors or a stored meter differs in any
// other way.
func meters(args []string) {
	fs := flag.NewFlagSet("meters", flag.ExitOnError)
	omURL := fs.String("openmeter-url", cmp.Or(os.Getenv("OPENMETER_URL"), "http://localhost:8888"), "OpenMeter's API ($OPENMETER_URL); its token, if any, is $OPENMETER_TOKEN")
	cfgJSON := fs.String("meters", os.Getenv("OPENMETER_METERS"), "the config's meters, as a JSON list ($OPENMETER_METERS)")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long the update may take")
	fs.Parse(args)
	var ms []openmeter.Meter
	if err := json.Unmarshal([]byte(*cfgJSON), &ms); err != nil {
		log.Fatalf("meters: -meters: %v", err)
	}
	if len(ms) == 0 {
		log.Fatal("meters: -meters lists no meters")
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	retry := openmeter.Retry{For: *timeout * 4 / 5, Every: 5 * time.Second}
	res, err := openmeter.UpdateMeters(ctx, openmeter.NewClient(*omURL, os.Getenv("OPENMETER_TOKEN")), ms, retry)
	switch {
	case err != nil:
		log.Fatalf("meters: %v", err)
	case res.APIAbsent:
		log.Printf("meters: no OpenMeter API at %s (not installed yet); nothing to update", *omURL)
	case res.APIRefused:
		log.Printf("WARN meters: OpenMeter's API at %s refused connections for %s (no endpoints: not installed yet, or down); "+
			"the stored meters were NOT checked or updated. If the API then fails to start with \"group by mismatch\", "+
			"follow \"Meters on upgrade\" in the usage docs (docs/src/content/docs/usage.mdx).", *omURL, retry.For)
	case len(res.Updated) == 0:
		log.Printf("meters: %d meters match the config or are not stored yet; nothing to update", len(ms))
	default:
		log.Printf("meters: added the config's new groupBy keys to %v", res.Updated)
	}
}
