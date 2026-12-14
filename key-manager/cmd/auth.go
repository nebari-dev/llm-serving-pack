package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// authSettings is how the key manager checks who is calling.
type authSettings struct {
	// dev turns sign-in off: every caller is the dev identity.
	dev bool
	// validator checks the access token the gateway forwards. Unused in dev.
	validator oidc.Config
}

// authFromEnv reads the sign-in settings. The key manager shows each person
// their own keys, so it fails closed: without dev mode it refuses to start
// unless both the issuer and the client are set, and it refuses dev mode
// beside an issuer, so a deployment cannot turn sign-in off by accident.
//
//   - LLM_DEV_MODE=true: no sign-in (a dev cluster only).
//   - LLM_OIDC_ISSUER_URL: the exact `iss` of the tokens the gateway forwards.
//   - LLM_OIDC_CLIENT_ID: the client the gateway signs people in with (the
//     NebariApp's provisioned client). A token must be issued to it: its
//     `azp` is this client, or its `aud` names it.
//   - LLM_OIDC_DISCOVERY_URL: where the discovery document is read, if not
//     the issuer.
//   - LLM_OIDC_KEYS_URL: the JWKS URL, such as an in-cluster Keycloak
//     address; set, the discovery document is not read.
//   - LLM_TRUSTED_CLIENTS: further clients accepted on a few routes (P14).
func authFromEnv(getenv func(string) string) (authSettings, error) {
	dev := strings.EqualFold(getenv("LLM_DEV_MODE"), "true")
	issuer := strings.TrimSpace(getenv("LLM_OIDC_ISSUER_URL"))
	clientID := strings.TrimSpace(getenv("LLM_OIDC_CLIENT_ID"))
	switch {
	case dev && issuer != "":
		return authSettings{}, errors.New("set either LLM_DEV_MODE=true or LLM_OIDC_ISSUER_URL, not both")
	case dev:
		return authSettings{dev: true}, nil
	case issuer == "":
		return authSettings{}, errors.New("LLM_OIDC_ISSUER_URL is required unless LLM_DEV_MODE=true: the key manager shows each person their own keys")
	case clientID == "":
		return authSettings{}, errors.New("LLM_OIDC_CLIENT_ID is required with LLM_OIDC_ISSUER_URL: without it any client in the realm would do")
	}
	trusted, err := parseTrustedClients(getenv("LLM_TRUSTED_CLIENTS"))
	if err != nil {
		return authSettings{}, fmt.Errorf("invalid LLM_TRUSTED_CLIENTS: %w", err)
	}
	discovery := strings.TrimSpace(getenv("LLM_OIDC_DISCOVERY_URL"))
	if discovery == "" {
		discovery = issuer
	}
	return authSettings{validator: oidc.Config{
		KeysURL:        strings.TrimSpace(getenv("LLM_OIDC_KEYS_URL")),
		DiscoveryURL:   discovery,
		Issuer:         issuer,
		ClientID:       clientID,
		AcceptAudience: true,
		Trusted:        trusted,
	}}, nil
}
