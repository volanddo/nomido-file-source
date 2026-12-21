package defaults_test

import (
	"encoding/json"
	"testing"

	"github.com/opencloud-eu/opencloud/services/web"
	"github.com/opencloud-eu/opencloud/services/web/pkg/config/defaults"
)

func TestNomidocloudBrandingDefaults(t *testing.T) {
	cfg := defaults.DefaultConfig()
	if !cfg.Web.Config.Options.DisableFeedbackLink {
		t.Errorf("expected DisableFeedbackLink to be true, got false")
	}
	if !cfg.Web.Config.Options.DisableSponsorLink {
		t.Errorf("expected DisableSponsorLink to be true, got false")
	}
	if got, want := cfg.Web.ThemePath, "/themes/opencloud/theme.json"; got != want {
		t.Errorf("expected ThemePath %q, got %q", want, got)
	}

	raw, err := web.Assets.ReadFile("assets/themes/opencloud/theme.json")
	if err != nil {
		t.Fatalf("failed to read embedded theme.json: %v", err)
	}

	var theme struct {
		Common struct {
			Name string `json:"name"`
		} `json:"common"`
	}
	if err := json.Unmarshal(raw, &theme); err != nil {
		t.Fatalf("failed to parse embedded theme.json: %v", err)
	}
	if got, want := theme.Common.Name, "Nomidocloud File"; got != want {
		t.Errorf("expected embedded theme common.name %q, got %q", want, got)
	}
}
