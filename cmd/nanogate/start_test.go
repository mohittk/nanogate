package main

import "testing"

func TestDashboardURLUsesLoopbackForWildcardListenAddress(t *testing.T) {
	tests := map[string]string{
		":8080":          "http://127.0.0.1:8080/ui",
		"0.0.0.0:9090":   "http://127.0.0.1:9090/ui",
		"[::1]:8080":     "http://[::1]:8080/ui",
		"localhost:8080": "http://localhost:8080/ui",
		"127.0.0.1:8080": "http://127.0.0.1:8080/ui",
	}
	for address, want := range tests {
		got, err := dashboardURL(address)
		if err != nil {
			t.Errorf("dashboardURL(%q): %v", address, err)
			continue
		}
		if got != want {
			t.Errorf("dashboardURL(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestHasFlagSupportsEqualsSyntax(t *testing.T) {
	if !hasFlag([]string{"-config=/tmp/nanogate.yaml"}, "-config") {
		t.Fatal("expected equals-style config flag to be recognized")
	}
	if hasFlag([]string{"-address", ":8080"}, "-config") {
		t.Fatal("unexpected config flag")
	}
}

func TestCommandForBuild(t *testing.T) {
	tests := []struct {
		command string
		version string
		want    string
	}{
		{command: "setup", version: "dev", want: "go run ./cmd/nanogate setup"},
		{command: "start", version: "dev", want: "make dev"},
		{command: "setup", version: "v0.1.3", want: "nanogate setup"},
		{command: "start", version: "v0.1.3", want: "nanogate start"},
	}
	for _, test := range tests {
		if got := commandForBuild(test.command, test.version); got != test.want {
			t.Errorf("commandForBuild(%q, %q) = %q, want %q",
				test.command, test.version, got, test.want)
		}
	}
}
