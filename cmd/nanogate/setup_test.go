package main

import (
	"bufio"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nanogate/internal/config"
	"nanogate/internal/firewall"
)

func TestConfigureModelPricingSupportsSelectedCurrency(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := configureModelPricing(bufio.NewReader(strings.NewReader("INR\n\n\n")), &output, &cfg, "gemma-4-E4B-it"); err != nil {
		t.Fatal(err)
	}
	price := cfg.Pricing["gemma-4-E4B-it"]
	if price.Currency != "INR" || price.InputPerMillion != 3 || price.OutputPerMillion != 8 {
		t.Fatalf("configured INR pricing = %+v", price)
	}
}

func TestConfigureModelPricingConvertsDefaultsToUSD(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := configureModelPricing(bufio.NewReader(strings.NewReader("USD\n\n\n")), &bytes.Buffer{}, &cfg, "gemma-4-E4B-it"); err != nil {
		t.Fatal(err)
	}
	price := cfg.Pricing["gemma-4-E4B-it"]
	wantInput := 3 / firewall.DefaultINRPerUSD
	wantOutput := 8 / firewall.DefaultINRPerUSD
	if price.Currency != "USD" || math.Abs(price.InputPerMillion-wantInput) > 1e-12 ||
		math.Abs(price.OutputPerMillion-wantOutput) > 1e-12 {
		t.Fatalf("configured USD pricing = %+v; want input=%v output=%v", price, wantInput, wantOutput)
	}
}

func TestConfigureModelPricingLeavesUnknownModelUnpricedWhenRatesOmitted(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := configureModelPricing(bufio.NewReader(strings.NewReader("INR\n\n\n")), &output, &cfg, "unlisted-model"); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Pricing) != 0 {
		t.Fatalf("unexpected pricing overrides: %+v", cfg.Pricing)
	}
	if !strings.Contains(output.String(), "capped requests") {
		t.Fatalf("missing unpriced-model warning: %s", output.String())
	}
}

func TestNormalizeUpstreamBaseURL(t *testing.T) {
	got, err := normalizeUpstreamBaseURL("https://cloud.olakrutrim.com/v1/")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://cloud.olakrutrim.com" {
		t.Fatalf("normalized URL = %q", got)
	}
	for _, invalid := range []string{
		"",
		"ftp://example.com",
		"https://user:secret@example.com",
		"https://example.com?token=secret",
		"not-a-url",
	} {
		if _, err := normalizeUpstreamBaseURL(invalid); err == nil {
			t.Errorf("expected %q to be rejected", invalid)
		}
	}
}

func TestWriteConfigCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := writeConfig(path, []byte("upstream: test\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestDataDirForConfigPathIsNextToConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "nanogate", "dev", "config.yaml")
	want := filepath.Join(filepath.Dir(configPath), "data")
	if got := dataDirForConfigPath(configPath); got != want {
		t.Fatalf("data directory for %q = %q, want %q", configPath, got, want)
	}
}

func TestSetupStartCommandMatchesConfiguredProfile(t *testing.T) {
	tests := []struct {
		name           string
		configPath     string
		explicitConfig bool
		buildVersion   string
		want           string
	}{
		{
			name:         "installed",
			buildVersion: "1.0.0",
			want:         "nanogate start",
		},
		{
			name:         "source default profile",
			buildVersion: "dev",
			want:         "go run ./cmd/nanogate start",
		},
		{
			name:           "source development profile",
			configPath:     "./nanogate/dev/config.yaml",
			explicitConfig: true,
			buildVersion:   "dev",
			want:           "make dev",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := setupStartCommand(test.configPath, test.explicitConfig, test.buildVersion)
			if got != test.want {
				t.Fatalf("setupStartCommand() = %q, want %q", got, test.want)
			}
		})
	}
}
