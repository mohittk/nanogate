package main

import (
	"testing"

	"nanogate/internal/config"
)

func TestResolveUpstreamsKeepsFirstUpstreamAsLegacyDefault(t *testing.T) {
	cfg := config.Config{
		Upstreams: []config.Upstream{
			{Name: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "openai-config-key"},
			{Name: "claude", BaseURL: "https://api.anthropic.com", APIKey: "claude-config-key"},
		},
	}
	upstreams, defaultName, err := resolveUpstreams(cfg, "", "", "environment-key")
	if err != nil {
		t.Fatal(err)
	}
	if defaultName != "openai" || upstreams["openai"].BaseURL != "https://api.openai.com" {
		t.Fatalf("default upstream = %q %+v", defaultName, upstreams["openai"])
	}
	if upstreams["openai"].APIKey != "environment-key" {
		t.Fatalf("default key = %q, want environment override", upstreams["openai"].APIKey)
	}
	if upstreams["claude"].APIKey != "claude-config-key" {
		t.Fatalf("non-default key = %q, want configured key", upstreams["claude"].APIKey)
	}
}

func TestResolveUpstreamsUsesConfiguredDefaultAndLegacyOverrides(t *testing.T) {
	cfg := config.Config{
		DefaultUpstream: "claude",
		Upstreams: []config.Upstream{
			{Name: "openai", BaseURL: "https://api.openai.com", APIKey: "openai-config-key"},
			{Name: "claude", BaseURL: "https://api.anthropic.com", APIKey: "claude-config-key"},
		},
	}
	upstreams, defaultName, err := resolveUpstreams(cfg, "https://proxy.example/v1", "flag-key", "environment-key")
	if err != nil {
		t.Fatal(err)
	}
	if defaultName != "claude" || upstreams["claude"].BaseURL != "https://proxy.example" ||
		upstreams["claude"].APIKey != "flag-key" {
		t.Fatalf("configured default overrides = %q %+v", defaultName, upstreams["claude"])
	}
	if upstreams["openai"].BaseURL != "https://api.openai.com" ||
		upstreams["openai"].APIKey != "openai-config-key" {
		t.Fatalf("non-default upstream was overridden: %+v", upstreams["openai"])
	}
}

func TestResolveUpstreamsPreservesLegacyServeFlagsWithoutConfig(t *testing.T) {
	upstreams, defaultName, err := resolveUpstreams(config.Config{}, "https://api.example/v1", "flag-key", "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if defaultName != "default" || upstreams["default"].BaseURL != "https://api.example" ||
		upstreams["default"].APIKey != "flag-key" {
		t.Fatalf("legacy upstream = %q %+v", defaultName, upstreams["default"])
	}
}

func TestResolveUpstreamsRejectsInvalidConfiguration(t *testing.T) {
	for name, cfg := range map[string]config.Config{
		"unknown default": {
			DefaultUpstream: "missing",
			Upstreams:       []config.Upstream{{Name: "openai", BaseURL: "https://api.openai.com"}},
		},
		"duplicate names": {
			Upstreams: []config.Upstream{
				{Name: "openai", BaseURL: "https://api.openai.com"},
				{Name: "openai", BaseURL: "https://api.openai.com"},
			},
		},
		"invalid URL": {
			Upstreams: []config.Upstream{{Name: "openai", BaseURL: "https://user:secret@example.com"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := resolveUpstreams(cfg, "", "", ""); err == nil {
				t.Fatal("expected invalid configuration to be rejected")
			}
		})
	}
}
