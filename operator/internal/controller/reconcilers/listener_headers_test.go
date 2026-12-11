/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package reconcilers

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// CONTRACT(C2): the token's client (azp) and audience (aud) headers are set
// by authentication only; a value the caller sent is removed first.
func TestCallerIdentityHeadersStripTokenClientAndAudience(t *testing.T) {
	policy := BuildListenerHeaderPolicy("nebari-gateway", "envoy-gateway-system", ExternalHTTPSListenerName, nil)
	removed, _, _ := unstructured.NestedStringSlice(policy.Object, "spec", "headers", "earlyRequestHeaders", "remove")

	tests := []struct {
		header string
	}{
		{"x-auth-client"},
		{"x-auth-audience"},
	}
	for _, tt := range tests {
		t.Run(tt.header, func(t *testing.T) {
			if !slices.Contains(CallerIdentityHeaders, tt.header) {
				t.Errorf("CallerIdentityHeaders = %v, want it to contain %s", CallerIdentityHeaders, tt.header)
			}
			if !slices.Contains(removed, tt.header) {
				t.Errorf("listener policy removes %v, want it to remove %s from the caller's request", removed, tt.header)
			}
		})
	}
}
