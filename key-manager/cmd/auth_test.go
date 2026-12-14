package main

import (
	"reflect"
	"testing"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func TestAuthFromEnv(t *testing.T) {
	const issuer = "https://keycloak.example.com/realms/nebari"
	tests := []struct {
		name    string
		env     map[string]string
		want    authSettings
		wantErr bool
	}{
		{name: "nothing set fails closed", env: map[string]string{}, wantErr: true},
		{name: "dev mode", env: map[string]string{"LLM_DEV_MODE": "true"}, want: authSettings{dev: true}},
		{name: "dev mode beside an issuer is refused", env: map[string]string{"LLM_DEV_MODE": "TRUE", "LLM_OIDC_ISSUER_URL": issuer, "LLM_OIDC_CLIENT_ID": "c"}, wantErr: true},
		{name: "issuer without a client is refused", env: map[string]string{"LLM_OIDC_ISSUER_URL": issuer}, wantErr: true},
		{name: "client without an issuer is refused", env: map[string]string{"LLM_OIDC_CLIENT_ID": "c"}, wantErr: true},
		{
			name: "gateway sign-in",
			env:  map[string]string{"LLM_OIDC_ISSUER_URL": issuer, "LLM_OIDC_CLIENT_ID": "llm-keys"},
			want: authSettings{validator: oidc.Config{DiscoveryURL: issuer, Issuer: issuer, ClientID: "llm-keys", AcceptAudience: true}},
		},
		{
			name: "in-cluster keys, discovery and trusted clients",
			env: map[string]string{
				"LLM_OIDC_ISSUER_URL":    issuer,
				"LLM_OIDC_CLIENT_ID":     "llm-keys",
				"LLM_OIDC_KEYS_URL":      "http://keycloak.keycloak:8080/realms/nebari/protocol/openid-connect/certs",
				"LLM_OIDC_DISCOVERY_URL": "http://keycloak.keycloak:8080/realms/nebari",
				"LLM_TRUSTED_CLIENTS":    `[{"clientId":"tapas","audience":"llm-models"}]`,
			},
			want: authSettings{validator: oidc.Config{
				KeysURL:        "http://keycloak.keycloak:8080/realms/nebari/protocol/openid-connect/certs",
				DiscoveryURL:   "http://keycloak.keycloak:8080/realms/nebari",
				Issuer:         issuer,
				ClientID:       "llm-keys",
				AcceptAudience: true,
				Trusted:        []oidc.TrustedClient{{ClientID: "tapas", Audience: "llm-models"}},
			}},
		},
		{name: "malformed trusted clients stop startup", env: map[string]string{"LLM_OIDC_ISSUER_URL": issuer, "LLM_OIDC_CLIENT_ID": "c", "LLM_TRUSTED_CLIENTS": "tapas"}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := authFromEnv(func(k string) string { return tc.env[k] })
			if (err != nil) != tc.wantErr {
				t.Fatalf("err: got %v, want error %v", err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
