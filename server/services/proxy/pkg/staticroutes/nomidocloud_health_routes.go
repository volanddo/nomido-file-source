// SPDX-License-Identifier: Apache-2.0

package staticroutes

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	pkgdefaults "github.com/opencloud-eu/opencloud/pkg/config/defaults"
	"github.com/opencloud-eu/opencloud/pkg/version"
)

const defaultMinMobileVersion = "1.0.0"

type healthFeaturesResponse struct {
	HubIntegration bool `json:"hub_integration"`
	WebRTCTunnel   bool `json:"webrtc_tunnel"`
}

type healthResponse struct {
	Status   string                 `json:"status"`
	Features healthFeaturesResponse `json:"features"`
}

type versionResponse struct {
	Version          string `json:"version"`
	WebBuildID       string `json:"web_build_id"`
	MinMobileVersion string `json:"min_mobile_version"`
	APILevel         int    `json:"api_level"`
}

// HandleHealth returns server health and enabled Nomidocloud feature flags.
func (s *StaticRouteHandler) HandleHealth(w http.ResponseWriter, _ *http.Request) {
	cfg := s.Config.NomidocloudHub
	writeJSON(w, http.StatusOK, healthResponse{
		Status: "ok",
		Features: healthFeaturesResponse{
			HubIntegration: cfg.Enabled,
			WebRTCTunnel:   false,
		},
	})
}

// ResolveWebBuildID returns the active web build ID from configured value or <coreAssetPath>/.build-id.
func ResolveWebBuildID(configured, coreAssetPath string) string {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		return trimmed
	}
	dir := strings.TrimSpace(coreAssetPath)
	if dir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, ".build-id"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// DefaultCoreAssetPath returns WEB_ASSET_CORE_PATH or falls back to <BaseDataPath>/web/assets/core.
func DefaultCoreAssetPath(baseDataPath string) string {
	if envPath := strings.TrimSpace(os.Getenv("WEB_ASSET_CORE_PATH")); envPath != "" {
		return envPath
	}
	base := strings.TrimSpace(baseDataPath)
	if base == "" {
		base = pkgdefaults.BaseDataPath()
	}
	return filepath.Join(base, "web", "assets", "core")
}

// HandleVersion returns server version metadata for LAN and mobile clients.
func (s *StaticRouteHandler) HandleVersion(w http.ResponseWriter, _ *http.Request) {
	cfg := s.Config.NomidocloudHub
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, versionResponse{
		Version:          version.GetString(),
		WebBuildID:       ResolveWebBuildID(cfg.WebBuildID, DefaultCoreAssetPath(cfg.BaseDataPath)),
		MinMobileVersion: defaultMinMobileVersion,
		APILevel:         1,
	})
}
