package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"nanogate/internal/store"
)

func TestSessionCLIStartReportAndEnd(t *testing.T) {
	tempDir := t.TempDir()
	dataDir := filepath.Join(tempDir, "data")
	configPath := filepath.Join(tempDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("address: 127.0.0.1:8123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	startOutput := captureStdout(t, func() {
		startSession([]string{
			"-name", "Review tool output",
			"-budget-usd", "0.50",
			"-config", configPath,
			"-data-dir", dataDir,
			"-base-url", "http://127.0.0.1:8123/v1",
		})
	})
	if strings.Contains(startOutput, "\x1b[") {
		t.Fatal("session start emitted ANSI colors when stdout was redirected")
	}
	idMatch := regexp.MustCompile(`ID: (task-[a-f0-9]+)`).FindStringSubmatch(startOutput)
	keyMatch := regexp.MustCompile(`NanoGate API key .*: (ng-[a-f0-9]+)`).FindStringSubmatch(startOutput)
	if len(idMatch) != 2 || len(keyMatch) != 2 {
		t.Fatalf("session start output lacks ID or generated key: %s", startOutput)
	}
	sessionID, apiKey := idMatch[1], keyMatch[1]

	reportOutput := captureStdout(t, func() {
		reportSession([]string{"-data-dir", dataDir, sessionID})
	})
	if !strings.Contains(reportOutput, "Name: Review tool output") ||
		!strings.Contains(reportOutput, "Budget cap: $0.500000 USD") ||
		strings.Contains(reportOutput, apiKey) {
		t.Fatalf("unexpected or sensitive session report output: %s", reportOutput)
	}

	endOutput := captureStdout(t, func() {
		endSession([]string{"-data-dir", dataDir, sessionID})
	})
	if !strings.Contains(endOutput, "Task session key revoked: "+sessionID) {
		t.Fatalf("unexpected session end output: %s", endOutput)
	}
	s, err := store.Open(filepath.Join(dataDir, "nanogate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	hash := sha256.Sum256([]byte(apiKey))
	valid, err := s.ValidateVirtualKey(context.Background(), hex.EncodeToString(hash[:]))
	if err != nil || valid {
		t.Fatalf("ended CLI key valid=%v err=%v", valid, err)
	}
}

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = writer
	run()
	if err := writer.Close(); err != nil {
		os.Stdout = original
		t.Fatal(err)
	}
	os.Stdout = original
	output, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}
