package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetLocalStateRemovesAppDataAndReferencedCredentials(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`data_dir: %q
upstreams:
  - name: openai
    base_url: https://api.openai.com
    keychain_account: key-one
  - name: claude
    base_url: https://api.anthropic.com
    keychain_account: key-two
  - name: alias
    base_url: https://api.example.com
    keychain_account: key-one
`, dataDir)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.WriteFile(filepath.Join(dataDir, "nanogate.db")+suffix, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unrelatedPath := filepath.Join(dataDir, "keep.txt")
	if err := os.WriteFile(unrelatedPath, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}

	credentials := &fakeUpstreamCredentialStore{values: map[string]string{
		"key-one": "secret-one",
		"key-two": "secret-two",
	}}
	var output bytes.Buffer
	confirmed := false
	confirm := func(io.Writer) (bool, error) {
		confirmed = true
		return true, nil
	}
	err := resetLocalState([]string{"-config", configPath}, &output, credentials, confirm)
	if err != nil {
		t.Fatal(err)
	}
	if !confirmed {
		t.Fatal("reset did not request confirmation")
	}
	for _, instruction := range []string{
		"request history, sessions, budgets, cache, and NanoGate client keys",
		"Stop NanoGate first.",
		"run `nanogate setup`",
	} {
		if !strings.Contains(output.String(), instruction) {
			t.Errorf("reset output is missing instruction %q: %s", instruction, output.String())
		}
	}
	for _, path := range []string{
		configPath,
		filepath.Join(dataDir, "nanogate.db"),
		filepath.Join(dataDir, "nanogate.db-wal"),
		filepath.Join(dataDir, "nanogate.db-shm"),
		filepath.Join(dataDir, "nanogate.db-journal"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("reset left %q behind (stat error: %v)", path, err)
		}
	}
	if contents, err := os.ReadFile(unrelatedPath); err != nil || string(contents) != "preserve" {
		t.Fatalf("reset changed unrelated data: contents=%q err=%v", contents, err)
	}
	if len(credentials.deleted) != 2 || credentials.values["key-one"] != "" || credentials.values["key-two"] != "" {
		t.Fatalf("reset did not remove unique provider credentials: %+v", credentials)
	}
}

func TestResetLocalStateCancellationPreservesEverything(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("data_dir: %q\n", dataDir)), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dataDir, "nanogate.db")
	if err := os.WriteFile(databasePath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := &fakeUpstreamCredentialStore{values: map[string]string{"key": "secret"}}

	var output bytes.Buffer
	err := resetLocalState([]string{"-config", configPath}, &output, credentials,
		func(io.Writer) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Reset cancelled. No data was removed.") {
		t.Fatalf("reset cancellation message = %q", output.String())
	}
	for _, path := range []string{configPath, databasePath} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("cancelled reset removed %q: %v", path, err)
		}
	}
	if len(credentials.deleted) != 0 || credentials.values["key"] != "secret" {
		t.Fatalf("cancelled reset changed credentials: %+v", credentials)
	}
}

func TestResetYesFlagSkipsConfirmation(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("data_dir: %q\n", dataDir)), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	err := resetLocalState([]string{"-config", configPath, "-yes"}, &bytes.Buffer{},
		&fakeUpstreamCredentialStore{}, func(io.Writer) (bool, error) {
			called = true
			return false, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("confirmation prompt ran despite -yes")
	}
}
