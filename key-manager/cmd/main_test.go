package main

import (
	"reflect"
	"testing"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func TestParseTrustedClients(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    []oidc.TrustedClient
		wantErr bool
	}{
		{name: "unset", in: "", want: nil},
		{name: "empty list", in: "[]", want: []oidc.TrustedClient{}},
		{name: "one entry", in: `[{"clientId":"javo-javo","audience":"llm-models"}]`,
			want: []oidc.TrustedClient{{ClientID: "javo-javo", Audience: "llm-models"}}},
		{name: "not JSON", in: "javo-javo", wantErr: true},
		{name: "an object, not a list", in: `{"clientId":"javo-javo","audience":"llm-models"}`, wantErr: true},
		{name: "unknown field", in: `[{"client":"javo-javo","audience":"llm-models"}]`, wantErr: true},
		{name: "missing audience", in: `[{"clientId":"javo-javo"}]`, wantErr: true},
		{name: "missing client", in: `[{"audience":"llm-models"}]`, wantErr: true},
		{name: "trailing data", in: `[] []`, wantErr: true},
		{name: "trailing bracket", in: `[]]`, wantErr: true},
		{name: "trailing brace", in: `[]}`, wantErr: true},
		{name: "entry then trailing bracket", in: `[{"clientId":"javo-javo","audience":"llm-models"}]]`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTrustedClients(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err: got %v, want error %v", err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
