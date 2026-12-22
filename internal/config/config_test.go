package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaultsAndPricingOverrides(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Address != "127.0.0.1:8080" {
		t.Fatalf("default address = %q", cfg.Address)
	}

	if cfg.ExchangeRates.INRPerUSD != 92.31 || cfg.ExchangeRates.AsOf != "2026-12-18" {
		t.Fatalf("default exchange rate = %+v", cfg.ExchangeRates)
	}

	path := filepath.Join(t.TempDir(), "nanogate.yaml")
	if err := os.WriteFile(path, []byte(`
address: localhost:9090
exchange_rates:
  inr_per_usd: 100
pricing:
  custom-model:
    currency: INR
    input_per_million: 2.5
    output_per_million: 7
  legacy-usd-model:
    input_per_million_usd: 1.5
    output_per_million_usd: 4
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	price, ok := cfg.Pricing["custom-model"]
	if !ok || price.Currency != "INR" || price.InputPerMillion != 2.5 || price.OutputPerMillion != 7 {
		t.Fatalf("custom currency pricing = %+v", price)
	}
	legacy, ok := cfg.Pricing["legacy-usd-model"]
	if !ok || legacy.InputPerMillionUSD != 1.5 || legacy.OutputPerMillionUSD != 4 {
		t.Fatalf("legacy USD pricing = %+v, exists=%v", legacy, ok)
	}
	if cfg.ExchangeRates.INRPerUSD != 100 {
		t.Fatalf("exchange rate = %v, want 100", cfg.ExchangeRates.INRPerUSD)
	}
}

func TestValidateUpstreamName(t *testing.T) {
	for _, name := range []string{"default", "claude-3", "open_ai", "provider.v2"} {
		if err := ValidateUpstreamName(name); err != nil {
			t.Errorf("valid name %q rejected: %v", name, err)
		}
	}
	for _, name := range []string{"", "-invalid", "has spaces", "api/key", strings.Repeat("a", 65)} {
		if err := ValidateUpstreamName(name); err == nil {
			t.Errorf("invalid name %q accepted", name)
		}
	}
}
