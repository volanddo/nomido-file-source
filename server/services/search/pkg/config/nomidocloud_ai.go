package config

import (
	"errors"
	"net/url"
	"time"
)

// AI configures the connection to the nomido-ai service used for OCR, text and media embeddings.
type AI struct {
	URL                string        `yaml:"url" env:"AI_SERVICE_URL;SEARCH_AI_SERVICE_URL" desc:"Base URL of the nomido-ai service. Empty disables all AI features." introductionVersion:"1.1.0"`
	APIKey             string        `yaml:"api_key" env:"AI_SERVICE_API_KEY;SEARCH_AI_SERVICE_API_KEY" desc:"API key sent to the nomido-ai service in the X-API-Key header. Required when the URL is set." introductionVersion:"1.1.0"`
	BackgroundTimeout  time.Duration `yaml:"background_timeout" env:"SEARCH_AI_BACKGROUND_TIMEOUT" desc:"Timeout of one background request to the nomido-ai service. One OCR request processes a whole PDF page by page. Defaults to 30m." introductionVersion:"1.1.0"`
	InteractiveTimeout time.Duration `yaml:"interactive_timeout" env:"SEARCH_AI_INTERACTIVE_TIMEOUT" desc:"Timeout of one interactive request (search query embedding) to the nomido-ai service. Defaults to 1500ms." introductionVersion:"1.1.0"`
	MaxDocumentBytes   uint64        `yaml:"max_document_bytes" env:"SEARCH_AI_MAX_DOCUMENT_BYTES" desc:"Maximum size in bytes of a document (PDF) sent for OCR. Defaults to 200 MiB." introductionVersion:"1.1.0"`
	MaxVideoBytes      uint64        `yaml:"max_video_bytes" env:"SEARCH_AI_MAX_VIDEO_BYTES" desc:"Maximum size in bytes of a video sent for frame embedding. Defaults to 2048 MiB." introductionVersion:"1.1.0"`
	MaxTextBytes       int           `yaml:"max_text_bytes" env:"SEARCH_AI_MAX_TEXT_BYTES" desc:"Maximum size in bytes of extracted text that is embedded per resource. Defaults to 10 MiB." introductionVersion:"1.1.0"`
	MaxPassages        int           `yaml:"max_passages" env:"SEARCH_AI_MAX_PASSAGES" desc:"Maximum number of passages embedded per resource. Defaults to 2000." introductionVersion:"1.1.0"`
}

// ValidateAI validates the AI configuration. An empty URL means AI is off.
func ValidateAI(a AI) error {
	if a.URL == "" {
		return nil
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return errors.New("AI_SERVICE_URL is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("AI_SERVICE_URL must use the http or https scheme")
	}
	if u.Host == "" {
		return errors.New("AI_SERVICE_URL must contain a host")
	}
	if a.APIKey == "" {
		return errors.New("AI_SERVICE_API_KEY is required when AI_SERVICE_URL is set")
	}
	return nil
}
