package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nanogate/internal/config"
)

type fakeUpstreamCredentialStore struct {
	values  map[string]string
	deleted []string
}

func (s *fakeUpstreamCredentialStore) Set(account, secret string) error {
	if s.values == nil {
		s.values = make(map[string]string)
	}
	s.values[account] = secret
	return nil
}

func (s *fakeUpstreamCredentialStore) Delete(account string) error {
	if s.values != nil {
		delete(s.values, account)
	}
	s.deleted = append(s.deleted, account)
	return nil
}

func TestManageUpstreamsPreservesConfigAndKeepsKeysOutOfYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	initial := `address: 127.0.0.1:9090
data_dir: ./custom-data
unrelated_setting: keep-me
pricing:
  model-a:
    currency: USD
    input_per_million: 1
    output_per_million: 2
upstreams:
  - name: openai
    base_url: https://api.openai.com
    api_key: legacy-config-key
`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := &fakeUpstreamCredentialStore{}
	var output bytes.Buffer
	prompt := func(io.Writer) (string, error) {
		return "first-claude-key", nil
	}

	if err := manageUpstreamCommand([]string{
		"add", "-config", path, "-name", "claude", "-url", "https://api.anthropic.com/v1/",
	}, &output, credentials, prompt, unexpectedUpstreamValue); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Address != "127.0.0.1:9090" || cfg.DataDir != "./custom-data" ||
		cfg.Pricing["model-a"].InputPerMillion != 1 {
		t.Fatalf("unrelated config changed: %+v", cfg)
	}
	if effectiveDefaultUpstream(cfg.DefaultUpstream, cfg.Upstreams) != "openai" || len(cfg.Upstreams) != 2 ||
		cfg.Upstreams[1].BaseURL != "https://api.anthropic.com" {
		t.Fatalf("added upstream config = %+v", cfg)
	}
	if cfg.Upstreams[1].APIKey != "" || cfg.Upstreams[1].KeychainAccount == "" {
		t.Fatalf("API key was not stored as a keychain reference: %+v", cfg.Upstreams[1])
	}
	configBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(configBytes), "first-claude-key") ||
		!strings.Contains(string(configBytes), "unrelated_setting: keep-me") {
		t.Fatalf("configuration leaked key or lost unrelated data: %s", configBytes)
	}
	firstAccount := cfg.Upstreams[1].KeychainAccount
	if credentials.values[firstAccount] != "first-claude-key" {
		t.Fatal("API key was not stored in the credential store")
	}

	output.Reset()
	if err := manageUpstreamCommand([]string{
		"update", "-config", path, "-name", "claude", "-url", "https://api.anthropic.com/v1",
		"-rotate-key", "-default",
	}, &output, credentials, func(io.Writer) (string, error) {
		return "rotated-claude-key", nil
	}, unexpectedUpstreamValue); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultUpstream != "claude" || cfg.Upstreams[1].APIKey != "" ||
		cfg.Upstreams[1].KeychainAccount == firstAccount {
		t.Fatalf("updated upstream config = %+v", cfg)
	}
	if _, found := credentials.values[firstAccount]; found {
		t.Fatal("old keychain credential was not removed after rotation")
	}

	output.Reset()
	if err := manageUpstreamCommand([]string{"list", "-config", path}, &output, credentials, prompt, unexpectedUpstreamValue); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "rotated-claude-key") || !strings.Contains(output.String(), "claude") {
		t.Fatalf("list output exposed a key or omitted provider: %s", output.String())
	}
	tableLines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(tableLines) < 7 || !strings.Contains(output.String(), "| Default") ||
		!strings.Contains(output.String(), "| Yes") || !strings.Contains(output.String(), "| Configured") {
		t.Fatalf("provider list is missing table columns or statuses: %s", output.String())
	}
	borderWidth := len(tableLines[1])
	for _, line := range tableLines[1:] {
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "|") && !strings.Contains(line, "API base URL") {
			if len(line) != borderWidth {
				t.Fatalf("provider table is not aligned: %s", output.String())
			}
		}
	}

	rotatedAccount := cfg.Upstreams[1].KeychainAccount
	if err := manageUpstreamCommand([]string{"remove", "-config", path, "-name", "claude"},
		&output, credentials, prompt, unexpectedUpstreamValue); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultUpstream != "openai" || len(cfg.Upstreams) != 1 {
		t.Fatalf("remove did not choose a remaining default: %+v", cfg)
	}
	if _, found := credentials.values[rotatedAccount]; found {
		t.Fatal("removed upstream keychain credential remains")
	}
}

func TestManageUpstreamsRejectsDuplicateAndLastRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`upstreams:
  - name: openai
    base_url: https://api.openai.com
`), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := &fakeUpstreamCredentialStore{}
	prompt := func(io.Writer) (string, error) {
		return "", errors.New("prompt should not be called")
	}
	for _, args := range [][]string{
		{"add", "-config", path, "-name", "openai", "-url", "https://other.example"},
		{"remove", "-config", path, "-name", "openai"},
	} {
		if err := manageUpstreamCommand(args, &bytes.Buffer{}, credentials, prompt, unexpectedUpstreamValue); err == nil {
			t.Errorf("manageUpstreamCommand(%v) unexpectedly succeeded", args)
		}
	}
}

func TestManageUpstreamsAddPromptsForMissingDetails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`upstreams:
  - name: openai
    base_url: https://api.openai.com
`), 0o600); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	credentials := &fakeUpstreamCredentialStore{}
	var prompted []string
	promptValue := func(_ io.Writer, label, _ string) (string, error) {
		prompted = append(prompted, label)
		switch label {
		case "Provider name":
			return "claude", nil
		case "OpenAI-compatible API base URL":
			return "https://api.anthropic.com/v1/", nil
		default:
			return "", errors.New("unexpected prompt")
		}
	}
	promptKey := func(io.Writer) (string, error) {
		return "claude-api-key", nil
	}

	if err := manageUpstreamCommand([]string{"add", "-config", path}, &output, credentials, promptKey, promptValue); err != nil {
		t.Fatal(err)
	}
	if strings.Join(prompted, ",") != "Provider name,OpenAI-compatible API base URL" {
		t.Fatalf("prompted fields = %v", prompted)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Upstreams) != 2 || cfg.Upstreams[1].Name != "claude" ||
		cfg.Upstreams[1].BaseURL != "https://api.anthropic.com" {
		t.Fatalf("added providers = %+v", cfg.Upstreams)
	}
	account := cfg.Upstreams[1].KeychainAccount
	if credentials.values[account] != "claude-api-key" {
		t.Fatal("API key was not stored in the credential store")
	}
}

func TestManageUpstreamsRenamePreservesDefaultAndRejectsDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	initial := `default_upstream: default
upstreams:
  - name: default
    base_url: https://cloud.olakrutrim.com
    keychain_account: krutrim-key
  - name: claude
    base_url: https://api.anthropic.com
    keychain_account: claude-key
`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	credentials := &fakeUpstreamCredentialStore{}
	var output bytes.Buffer
	if err := manageUpstreamCommand([]string{
		"update", "-config", path, "-name", "default", "-new-name", "krutrim",
	}, &output, credentials, func(io.Writer) (string, error) {
		return "", errors.New("key prompt should not be called")
	}, unexpectedUpstreamValue); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultUpstream != "krutrim" || cfg.Upstreams[0].Name != "krutrim" ||
		cfg.Upstreams[0].KeychainAccount != "krutrim-key" {
		t.Fatalf("renamed provider config = %+v", cfg)
	}
	if !strings.Contains(output.String(), `Renamed provider "default" to "krutrim".`) {
		t.Fatalf("rename confirmation missing: %s", output.String())
	}

	if err := manageUpstreamCommand([]string{
		"update", "-config", path, "-name", "krutrim", "-new-name", "claude",
	}, &output, credentials, func(io.Writer) (string, error) {
		return "", errors.New("key prompt should not be called")
	}, unexpectedUpstreamValue); err == nil {
		t.Fatal("renaming to an existing provider unexpectedly succeeded")
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultUpstream != "krutrim" || cfg.Upstreams[0].Name != "krutrim" {
		t.Fatalf("duplicate rename changed config: %+v", cfg)
	}
}

func unexpectedUpstreamValue(io.Writer, string, string) (string, error) {
	return "", errors.New("prompt should not be called")
}
