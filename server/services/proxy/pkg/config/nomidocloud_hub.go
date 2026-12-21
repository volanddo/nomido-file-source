package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
)

// NomidocloudHub configures Nomidocloud Hub SSO, Home integration, and entitlement enforcement.
type NomidocloudHub struct {
	Enabled              bool                  `yaml:"enabled" env:"HUB_INTEGRATION_ENABLED" desc:"Enable Nomidocloud Hub SSO and entitlement enforcement."`
	HubURL               string                `yaml:"hub_url" env:"HUB_URL" desc:"Base URL of the Nomidocloud Hub."`
	AuthMode             string                `yaml:"auth_mode" env:"HUB_AUTH_MODE" desc:"Authentication mode: hub_only, hub_and_local, or local_only."`
	SessionSigningSecret string                `yaml:"session_signing_secret" env:"HUB_SESSION_SIGNING_SECRET" desc:"HMAC signing secret for Hub SSO session tokens." mask:"password"`
	BaseDataPath         string                `yaml:"base_data_path" env:"OC_BASE_DATA_PATH" desc:"Base data path for proxy configuration."`
	WebBuildID           string                `yaml:"web_build_id" env:"NOMIDOCLOUD_WEB_BUILD_ID" desc:"Build identifier of the bundled Nomidocloud web client."`
	Home                 nomidohome.HomeConfig `yaml:"home"`
}

// NormalizeAndValidate normalizes URLs/identifiers and validates Hub and Home integration settings.
func (h *NomidocloudHub) NormalizeAndValidate() error {
	h.HubURL = strings.TrimRight(strings.TrimSpace(h.HubURL), "/")
	h.AuthMode = strings.TrimSpace(h.AuthMode)
	h.BaseDataPath = strings.TrimSpace(h.BaseDataPath)
	h.WebBuildID = strings.TrimSpace(h.WebBuildID)
	h.normalizeHomeConfig()

	switch h.AuthMode {
	case "", "hub_only", "hub_and_local", "local_only":
	default:
		return fmt.Errorf("invalid hub auth_mode %q: must be one of hub_only, hub_and_local, local_only", h.AuthMode)
	}

	if err := h.Home.Validate(); err != nil {
		return err
	}

	if h.Enabled && !h.Home.Enabled() {
		return errors.New("NOMIDO_HOME_ID is required when HUB_INTEGRATION_ENABLED is true")
	}

	return nil
}

func (h *NomidocloudHub) normalizeHomeConfig() {
	h.Home.HomeID = strings.TrimSpace(h.Home.HomeID)
	h.Home.InternalURL = strings.TrimRight(strings.TrimSpace(h.Home.InternalURL), "/")
	h.Home.OIDCJWKSURL = strings.TrimSpace(h.Home.OIDCJWKSURL)
	h.Home.ProvisioningToken = strings.TrimSpace(h.Home.ProvisioningToken)
	h.Home.HubJWKSURL = strings.TrimSpace(h.Home.HubJWKSURL)
	h.Home.StorageNotifyURL = strings.TrimRight(strings.TrimSpace(h.Home.StorageNotifyURL), "/")
	if h.Home.StorageNotifyURL == "" {
		h.Home.StorageNotifyURL = strings.TrimRight(strings.TrimSpace(os.Getenv("HOME_STORAGE_NOTIFY_URL")), "/")
	}
	if !h.Home.Enabled() {
		return
	}
	if h.Home.InternalURL == "" {
		h.Home.InternalURL = nomidohome.DefaultInternalURL
	}
	if h.Home.OIDCJWKSURL == "" {
		h.Home.OIDCJWKSURL = nomidohome.DefaultOIDCJWKSURL
	}
}
