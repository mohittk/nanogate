package main

import (
	"fmt"
	"strings"

	"nanogate/internal/config"
	"nanogate/internal/proxy"
	"nanogate/internal/securestore"
)

func resolveUpstreams(cfg config.Config, cliBaseURL, cliAPIKey, envAPIKey string) (map[string]proxy.NamedUpstream, string, error) {
	if len(cfg.Upstreams) == 0 {
		if cfg.DefaultUpstream != "" && cfg.DefaultUpstream != "default" {
			return nil, "", fmt.Errorf("default upstream %q is not configured", cfg.DefaultUpstream)
		}
		baseURL := cliBaseURL
		if baseURL == "" {
			baseURL = "http://127.0.0.1:8081"
		}
		normalizedURL, err := normalizeUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, "", fmt.Errorf("invalid default upstream URL: %w", err)
		}
		apiKey := cliAPIKey
		if apiKey == "" {
			apiKey = envAPIKey
		}
		return map[string]proxy.NamedUpstream{
			"default": {Name: "default", BaseURL: normalizedURL, APIKey: apiKey},
		}, "default", nil
	}

	defaultName := strings.TrimSpace(cfg.DefaultUpstream)
	if defaultName == "" {
		defaultName = strings.TrimSpace(cfg.Upstreams[0].Name)
		if defaultName == "" {
			defaultName = "default"
		}
	}
	if err := config.ValidateUpstreamName(defaultName); err != nil {
		return nil, "", fmt.Errorf("invalid default upstream name: %w", err)
	}

	upstreams := make(map[string]proxy.NamedUpstream, len(cfg.Upstreams))
	for index, configured := range cfg.Upstreams {
		name := configured.Name
		if strings.TrimSpace(name) == "" && index == 0 {
			name = "default"
		}
		if err := config.ValidateUpstreamName(name); err != nil {
			return nil, "", fmt.Errorf("invalid configured upstream name: %w", err)
		}
		if _, exists := upstreams[name]; exists {
			return nil, "", fmt.Errorf("duplicate upstream name %q", name)
		}

		baseURL := configured.BaseURL
		if name == defaultName && cliBaseURL != "" {
			baseURL = cliBaseURL
		}
		if baseURL == "" && name == "default" {
			baseURL = "http://127.0.0.1:8081"
		}
		normalizedURL, err := normalizeUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, "", fmt.Errorf("invalid base URL for upstream %q: %w", name, err)
		}

		apiKey := configured.APIKey
		if name == defaultName {
			if cliAPIKey != "" {
				apiKey = cliAPIKey
			} else if envAPIKey != "" {
				apiKey = envAPIKey
			}
		}
		if apiKey == "" && configured.KeychainAccount != "" {
			apiKey, err = securestore.Get(configured.KeychainAccount)
			if err != nil {
				return nil, "", fmt.Errorf("load key for upstream %q: %w", name, err)
			}
		}

		upstreams[name] = proxy.NamedUpstream{
			Name:    name,
			BaseURL: normalizedURL,
			APIKey:  apiKey,
		}
	}
	if _, ok := upstreams[defaultName]; !ok {
		return nil, "", fmt.Errorf("default upstream %q is not configured", defaultName)
	}
	return upstreams, defaultName, nil
}
