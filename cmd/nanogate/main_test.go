package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nanogate/internal/store"
)

func TestIsLoopbackAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
		if !isLoopbackAddress(address) {
			t.Errorf("%q should be loopback", address)
		}
	}
	for _, address := range []string{":8080", "0.0.0.0:8080", "192.0.2.1:8080"} {
		if isLoopbackAddress(address) {
			t.Errorf("%q should not be loopback", address)
		}
	}
}

func TestTerminalColorHonorsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	if got := cliSuccess("ready"); got != "ready" {
		t.Fatalf("colored output with NO_COLOR set = %q, want plain text", got)
	}
}

func TestKeygenStoresOnlyHashInConfiguredDataDir(t *testing.T) {
	tempDir := t.TempDir()
	dataDir := filepath.Join(tempDir, "data")
	configPath := filepath.Join(tempDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("data_dir: "+dataDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	output := strings.TrimSpace(captureStdout(t, func() {
		keygen([]string{"-name", "regular-client", "-config", configPath})
	}))
	if !strings.HasPrefix(output, "ng-") {
		t.Fatalf("keygen output = %q, want NanoGate key", output)
	}
	hash := sha256.Sum256([]byte(output))
	s, err := store.Open(filepath.Join(dataDir, "nanogate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	valid, err := s.ValidateVirtualKey(context.Background(), hex.EncodeToString(hash[:]))
	if err != nil || !valid {
		t.Fatalf("generated key validation = %v, err=%v", valid, err)
	}
}
