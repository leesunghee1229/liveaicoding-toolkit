package testutil

import "ai-mvp/ai-toolkit/internal/config"

// Config returns the minimum AppConfig needed by package tests that exercise API clients.
func Config(apiURL string) *config.AppConfig {
	return &config.AppConfig{
		APIURL:  apiURL,
		UserHP:  "01000000000",
		UserKey: "test-key",
	}
}
