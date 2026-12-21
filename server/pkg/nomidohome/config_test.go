package nomidohome

import "testing"

func TestHomeConfig(t *testing.T) {
	t.Run("disabled by default when NOMIDO_HOME_ID is unset", func(t *testing.T) {
		t.Setenv("NOMIDO_HOME_ID", "")
		t.Setenv("HOME_INTERNAL_URL", "")
		t.Setenv("HOME_OIDC_JWKS_URL", "")
		t.Setenv("HOME_PROVISIONING_TOKEN", "")
		t.Setenv("HUB_JWKS_URL", "")
		t.Setenv("STORAGE_USERS_HOME_NOTIFY_URL", "")

		cfg := LoadFromEnv()
		if cfg.Enabled() {
			t.Fatalf("expected Enabled() == false when NOMIDO_HOME_ID is empty")
		}
		if cfg.InternalURL != DefaultInternalURL {
			t.Fatalf("expected default InternalURL %q, got %q", DefaultInternalURL, cfg.InternalURL)
		}
		if cfg.OIDCJWKSURL != DefaultOIDCJWKSURL {
			t.Fatalf("expected default OIDCJWKSURL %q, got %q", DefaultOIDCJWKSURL, cfg.OIDCJWKSURL)
		}
		if cfg.ExpectedIssuer() != "" || cfg.ExpectedAudience() != "" {
			t.Fatalf("expected empty issuer/audience when disabled, got %q / %q", cfg.ExpectedIssuer(), cfg.ExpectedAudience())
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected disabled config to validate cleanly, got %v", err)
		}
	})

	t.Run("loads env overrides and computes issuer and audience", func(t *testing.T) {
		t.Setenv("NOMIDO_HOME_ID", "  11111111-1111-1111-1111-111111111111  ")
		t.Setenv("HOME_INTERNAL_URL", "http://home-custom:8781/")
		t.Setenv("HOME_OIDC_JWKS_URL", "https://home-custom:8780/oidc/jwks.json")
		t.Setenv("HOME_PROVISIONING_TOKEN", "prov-secret-token")
		t.Setenv("HUB_JWKS_URL", "https://nomidocloud.com/.well-known/jwks.json")
		t.Setenv("STORAGE_USERS_HOME_NOTIFY_URL", "http://storage-users:9158/")

		cfg := LoadFromEnv()
		if !cfg.Enabled() {
			t.Fatalf("expected Enabled() == true")
		}
		if cfg.HomeID != "11111111-1111-1111-1111-111111111111" {
			t.Fatalf("unexpected HomeID %q", cfg.HomeID)
		}
		if cfg.InternalURL != "http://home-custom:8781" {
			t.Fatalf("unexpected InternalURL %q", cfg.InternalURL)
		}
		if cfg.OIDCJWKSURL != "https://home-custom:8780/oidc/jwks.json" {
			t.Fatalf("unexpected OIDCJWKSURL %q", cfg.OIDCJWKSURL)
		}
		if cfg.ProvisioningToken != "prov-secret-token" {
			t.Fatalf("unexpected ProvisioningToken %q", cfg.ProvisioningToken)
		}
		if cfg.HubJWKSURL != "https://nomidocloud.com/.well-known/jwks.json" {
			t.Fatalf("unexpected HubJWKSURL %q", cfg.HubJWKSURL)
		}
		if cfg.StorageNotifyURL != "http://storage-users:9158" {
			t.Fatalf("unexpected StorageNotifyURL %q", cfg.StorageNotifyURL)
		}
		if got, want := cfg.ExpectedIssuer(), "nomido-home:11111111-1111-1111-1111-111111111111"; got != want {
			t.Fatalf("ExpectedIssuer() = %q, want %q", got, want)
		}
		if got, want := cfg.ExpectedAudience(), "file:11111111-1111-1111-1111-111111111111"; got != want {
			t.Fatalf("ExpectedAudience() = %q, want %q", got, want)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected valid config, got %v", err)
		}
	})

	t.Run("validates URLs, ports, userinfo, and home_id", func(t *testing.T) {
		validIPv6 := HomeConfig{
			HomeID:      "home-123",
			InternalURL: "http://[::1]:7781",
			OIDCJWKSURL: "http://[::1]:7780/oidc/jwks.json",
		}
		if err := validIPv6.Validate(); err != nil {
			t.Fatalf("expected IPv6 URLs to be valid, got %v", err)
		}

		invalidCases := []struct {
			name string
			cfg  HomeConfig
		}{
			{
				name: "home_id with colon",
				cfg:  HomeConfig{HomeID: "home:123"},
			},
			{
				name: "home_id with whitespace",
				cfg:  HomeConfig{HomeID: "home 123"},
			},
			{
				name: "internal url with userinfo",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http://user:pass@home:7781"},
			},
			{
				name: "jwks url with userinfo",
				cfg:  HomeConfig{HomeID: "h1", OIDCJWKSURL: "https://token@home:7780/oidc/jwks.json"},
			},
			{
				name: "hub jwks url with invalid scheme",
				cfg:  HomeConfig{HomeID: "h1", HubJWKSURL: "ftp://hub.example/jwks.json"},
			},
			{
				name: "port zero",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http://home:0"},
			},
			{
				name: "port above 65535",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http://home:65536"},
			},
			{
				name: "empty port after colon",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http://home:"},
			},
			{
				name: "ipv6 invalid port",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http://[::1]:70000"},
			},
			{
				name: "missing host",
				cfg:  HomeConfig{HomeID: "h1", InternalURL: "http:///internal"},
			},
			{
				name: "fragment not allowed",
				cfg:  HomeConfig{HomeID: "h1", StorageNotifyURL: "http://storage:9158/#frag"},
			},
		}

		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				if err := tc.cfg.Validate(); err == nil {
					t.Fatalf("expected validation error for %s, got nil", tc.name)
				}
			})
		}
	})
}
