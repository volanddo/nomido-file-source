package nomidohome

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	// DefaultInternalURL is the default Home internal API base URL inside the Docker network.
	DefaultInternalURL = "http://home:7781"
	// DefaultOIDCJWKSURL is the default Home OIDC JWKS URL inside the Docker network.
	DefaultOIDCJWKSURL = "http://home:7780/oidc/jwks.json"
)

// HomeConfig holds Nomidocloud Home runtime configuration shared across OpenCloud services.
type HomeConfig struct {
	HomeID            string `yaml:"home_id" env:"NOMIDO_HOME_ID"`
	InternalURL       string `yaml:"internal_url" env:"HOME_INTERNAL_URL"`
	OIDCJWKSURL       string `yaml:"oidc_jwks_url" env:"HOME_OIDC_JWKS_URL"`
	ProvisioningToken string `yaml:"provisioning_token" env:"HOME_PROVISIONING_TOKEN"`
	HubJWKSURL        string `yaml:"hub_jwks_url" env:"HUB_JWKS_URL"`
	StorageNotifyURL  string `yaml:"storage_notify_url" env:"STORAGE_USERS_HOME_NOTIFY_URL"`
}

// LoadFromEnv loads HomeConfig from environment variables with default internal/JWKS URLs.
func LoadFromEnv() HomeConfig {
	cfg := HomeConfig{
		HomeID:            strings.TrimSpace(os.Getenv("NOMIDO_HOME_ID")),
		InternalURL:       strings.TrimRight(strings.TrimSpace(os.Getenv("HOME_INTERNAL_URL")), "/"),
		OIDCJWKSURL:       strings.TrimSpace(os.Getenv("HOME_OIDC_JWKS_URL")),
		ProvisioningToken: strings.TrimSpace(os.Getenv("HOME_PROVISIONING_TOKEN")),
		HubJWKSURL:        strings.TrimSpace(os.Getenv("HUB_JWKS_URL")),
		StorageNotifyURL:  strings.TrimRight(strings.TrimSpace(os.Getenv("STORAGE_USERS_HOME_NOTIFY_URL")), "/"),
	}
	if cfg.InternalURL == "" {
		cfg.InternalURL = DefaultInternalURL
	}
	if cfg.OIDCJWKSURL == "" {
		cfg.OIDCJWKSURL = DefaultOIDCJWKSURL
	}
	return cfg
}

// Enabled reports whether Nomidocloud Home mode is enabled.
func (c HomeConfig) Enabled() bool {
	return strings.TrimSpace(c.HomeID) != ""
}

// ExpectedIssuer returns the expected OIDC issuer claim for Home tokens.
func (c HomeConfig) ExpectedIssuer() string {
	id := strings.TrimSpace(c.HomeID)
	if id == "" {
		return ""
	}
	return "nomido-home:" + id
}

// ExpectedAudience returns the expected OIDC audience claim for File tokens.
func (c HomeConfig) ExpectedAudience() string {
	id := strings.TrimSpace(c.HomeID)
	if id == "" {
		return ""
	}
	return "file:" + id
}

// Validate checks HomeID formatting and validates all configured URLs without userinfo.
func (c HomeConfig) Validate() error {
	homeID := strings.TrimSpace(c.HomeID)
	if homeID != "" && strings.ContainsAny(homeID, " \t\r\n:") {
		return errors.New("NOMIDO_HOME_ID must not contain whitespace or ':'")
	}
	if err := validateOptionalHTTPURL("HOME_INTERNAL_URL", c.InternalURL); err != nil {
		return err
	}
	if err := validateOptionalHTTPURL("HOME_OIDC_JWKS_URL", c.OIDCJWKSURL); err != nil {
		return err
	}
	if err := validateOptionalHTTPURL("HUB_JWKS_URL", c.HubJWKSURL); err != nil {
		return err
	}
	if err := validateOptionalHTTPURL("STORAGE_USERS_HOME_NOTIFY_URL", c.StorageNotifyURL); err != nil {
		return err
	}
	return nil
}

func validateOptionalHTTPURL(name, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	_, err := validateHTTPURL(name, trimmed)
	return err
}

func validateHTTPURL(name, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%s is invalid: %w", name, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%s must use http or https scheme", name)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s must not contain userinfo", name)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("%s must include a host", name)
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("%s must not contain a fragment", name)
	}
	if err := validateHostPort(name, u.Host); err != nil {
		return "", err
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func validateHostPort(name, host string) error {
	if !hasPortSeparator(host) {
		return nil
	}
	_, portStr, err := net.SplitHostPort(host)
	if err != nil {
		return fmt.Errorf("%s has invalid host/port: %w", name, err)
	}
	if portStr == "" {
		return fmt.Errorf("%s has empty port", name)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%s has invalid port %q", name, portStr)
	}
	return nil
}

func hasPortSeparator(host string) bool {
	if strings.HasPrefix(host, "[") {
		idx := strings.LastIndex(host, "]")
		return idx != -1 && strings.Contains(host[idx+1:], ":")
	}
	return strings.Contains(host, ":")
}
