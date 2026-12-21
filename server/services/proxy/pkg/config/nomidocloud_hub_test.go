package config_test

import (
	"testing"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestNomidocloudHubNormalizeAndValidate(t *testing.T) {
	t.Run("trims trailing slashes and whitespace", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled:      true,
			HubURL:       " https://hub.nomidocloud.com/// ",
			AuthMode:     " hub_and_local ",
			BaseDataPath: " /var/lib/opencloud ",
			WebBuildID:   " build-42 ",
			Home: nomidohome.HomeConfig{
				HomeID: " home-01 ",
			},
		}
		require.NoError(t, cfg.NormalizeAndValidate())
		require.Equal(t, "https://hub.nomidocloud.com", cfg.HubURL)
		require.Equal(t, "hub_and_local", cfg.AuthMode)
		require.Equal(t, "/var/lib/opencloud", cfg.BaseDataPath)
		require.Equal(t, "build-42", cfg.WebBuildID)
		require.Equal(t, "home-01", cfg.Home.HomeID)
	})

	t.Run("accepts all valid auth modes", func(t *testing.T) {
		for _, mode := range []string{"", "hub_only", "hub_and_local", "local_only"} {
			cfg := config.NomidocloudHub{
				Enabled:  false,
				AuthMode: mode,
			}
			require.NoError(t, cfg.NormalizeAndValidate(), "mode=%q", mode)
		}
	})

	t.Run("rejects invalid auth mode", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled:  true,
			HubURL:   "https://hub.nomidocloud.com",
			AuthMode: "invalid_mode",
			Home: nomidohome.HomeConfig{
				HomeID: "home-01",
			},
		}
		err := cfg.NormalizeAndValidate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "auth_mode")
	})

	t.Run("rejects colon in home_id", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled: true,
			HubURL:  "https://hub.nomidocloud.com",
			Home: nomidohome.HomeConfig{
				HomeID: "file:home-01",
			},
		}
		err := cfg.NormalizeAndValidate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "NOMIDO_HOME_ID")
	})

	t.Run("requires NOMIDO_HOME_ID when enabled", func(t *testing.T) {
		cfgMissingHome := config.NomidocloudHub{
			Enabled: true,
			HubURL:  "https://hub.nomidocloud.com",
		}
		err := cfgMissingHome.NormalizeAndValidate()
		require.Error(t, err)
		require.Contains(t, err.Error(), "NOMIDO_HOME_ID")
	})
}

func TestNomidocloudHubHomeMode(t *testing.T) {
	t.Run("skips hub_url when NOMIDO_HOME_ID is set", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled:  true,
			AuthMode: "hub_and_local",
			Home: nomidohome.HomeConfig{
				HomeID:            "11111111-1111-4111-8111-111111111111",
				ProvisioningToken: "prov-secret",
				HubJWKSURL:        "https://hub.example.com/.well-known/jwks.json",
			},
		}
		require.NoError(t, cfg.NormalizeAndValidate())
		require.Equal(t, "11111111-1111-4111-8111-111111111111", cfg.Home.HomeID)
		require.Equal(t, nomidohome.DefaultInternalURL, cfg.Home.InternalURL)
		require.Equal(t, nomidohome.DefaultOIDCJWKSURL, cfg.Home.OIDCJWKSURL)
	})

	t.Run("preserves explicit home URLs", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled: true,
			Home: nomidohome.HomeConfig{
				HomeID:           "home-42",
				InternalURL:      "http://home-svc:8781/",
				OIDCJWKSURL:      "http://home-svc:8780/oidc/jwks.json",
				StorageNotifyURL: "http://storage-users:9158/internal/home-moved/",
			},
		}
		require.NoError(t, cfg.NormalizeAndValidate())
		require.Equal(t, "home-42", cfg.Home.HomeID)
		require.Equal(t, "http://home-svc:8781", cfg.Home.InternalURL)
		require.Equal(t, "http://home-svc:8780/oidc/jwks.json", cfg.Home.OIDCJWKSURL)
		require.Equal(t, "http://storage-users:9158/internal/home-moved", cfg.Home.StorageNotifyURL)
	})

	t.Run("rejects invalid home config URLs and home_id", func(t *testing.T) {
		badURL := config.NomidocloudHub{
			Enabled: true,
			Home: nomidohome.HomeConfig{
				HomeID:      "home-42",
				OIDCJWKSURL: "http://user:pass@home:7780/oidc/jwks.json",
			},
		}
		require.Error(t, badURL.NormalizeAndValidate())

		badID := config.NomidocloudHub{
			Enabled: true,
			Home: nomidohome.HomeConfig{
				HomeID: "home:bad",
			},
		}
		require.Error(t, badID.NormalizeAndValidate())
	})
}
