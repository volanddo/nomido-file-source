package config_test

import (
	"strings"
	"testing"

	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
)

func TestValidateAI(t *testing.T) {
	cases := []struct {
		name    string
		ai      config.AI
		wantErr string
	}{
		{"empty", config.AI{}, ""},
		{"empty url with key", config.AI{APIKey: "k"}, ""},
		{"ftp scheme", config.AI{URL: "ftp://x", APIKey: "k"}, "http or https"},
		{"no host", config.AI{URL: "http://", APIKey: "k"}, "host"},
		{"no key", config.AI{URL: "http://ai:8000"}, "AI_SERVICE_API_KEY is required when AI_SERVICE_URL is set"},
		{"valid", config.AI{URL: "http://ai:8000", APIKey: "k"}, ""},
		{"valid https", config.AI{URL: "https://ai.example", APIKey: "k"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := config.ValidateAI(tc.ai)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
