package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
	"nanogate/internal/firewall"
)

type Config struct {
	Address         string                           `yaml:"address"`
	DataDir         string                           `yaml:"data_dir"`
	DefaultModel    string                           `yaml:"default_model"`
	DefaultUpstream string                           `yaml:"default_upstream,omitempty"`
	APIKeys         []string                         `yaml:"api_keys"`
	Upstreams       []Upstream                       `yaml:"upstreams"`
	Pricing         map[string]firewall.ModelPricing `yaml:"pricing"`
	ExchangeRates   ExchangeRates                    `yaml:"exchange_rates"`
	Circuit         Circuit                          `yaml:"circuit"`
	PII             PII                              `yaml:"pii"`
	Cache           Cache                            `yaml:"cache"`
}

type Upstream struct {
	Name            string `yaml:"name"`
	BaseURL         string `yaml:"base_url"`
	APIKey          string `yaml:"api_key,omitempty"`
	KeychainAccount string `yaml:"keychain_account,omitempty"`
}

func ValidateUpstreamName(name string) error {
	if len(name) < 1 || len(name) > 64 {
		return fmt.Errorf("upstream name must be between 1 and 64 characters")
	}
	for index, char := range name {
		valid := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || index > 0 && (char == '.' || char == '_' || char == '-')
		if !valid {
			return fmt.Errorf("upstream name must start with a letter or number and contain only letters, numbers, '.', '_' or '-'")
		}
	}
	return nil
}

type ExchangeRates struct {
	INRPerUSD float64 `yaml:"inr_per_usd"`
	AsOf      string  `yaml:"as_of"`
}

type Circuit struct {
	WindowSeconds   int     `yaml:"window_seconds"`
	TripThreshold   int     `yaml:"trip_threshold"`
	TripSeconds     int     `yaml:"trip_seconds"`
	HistorySize     int     `yaml:"history_size"`
	SimilarityFloor float64 `yaml:"similarity_floor"`
}

type PII struct {
	Enabled bool `yaml:"enabled"`
}

type Cache struct {
	Enabled    bool    `yaml:"enabled"`
	Similarity float64 `yaml:"similarity"`
	MaxEntries int     `yaml:"max_entries"`
}

func Load(path string) (Config, error) {
	cfg := Config{
		Address: "127.0.0.1:8080",
		DataDir: "./data",
		ExchangeRates: ExchangeRates{
			INRPerUSD: firewall.DefaultINRPerUSD,
			AsOf:      "2026-12-18",
		},
		Circuit: Circuit{
			WindowSeconds:   60,
			TripThreshold:   3,
			TripSeconds:     120,
			HistorySize:     10,
			SimilarityFloor: 0.92,
		},
		PII:   PII{Enabled: true},
		Cache: Cache{Enabled: true, Similarity: 0.94, MaxEntries: 10000},
	}
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config: %w", err)
	}
	return cfg, nil
}
