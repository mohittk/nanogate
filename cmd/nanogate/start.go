package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func start(args []string) {
	if !hasFlag(args, "-config") {
		path, err := defaultConfigPath()
		if err != nil {
			log.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			if os.IsNotExist(err) {
				log.Fatalf("NanoGate is not configured; run `%s` first", commandForBuild("setup", version))
			}
			log.Fatalf("inspect NanoGate configuration: %v", err)
		}
		args = append([]string{"-config", path}, args...)
	}
	serve(args, true)
}

func commandForBuild(command, buildVersion string) string {
	if buildVersion == "dev" {
		if command == "start" {
			return "make dev"
		}
		return "go run ./cmd/nanogate " + command
	}
	return "nanogate " + command
}

func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
	}
	return false
}

func runServer(address string, handler http.Handler, openUI bool) error {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	server := &http.Server{Handler: handler}
	if !openUI {
		err := server.Serve(listener)
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}

	dashboardAddress := listener.Addr().String()
	dashboardURL, err := dashboardURL(dashboardAddress)
	if err != nil {
		_ = listener.Close()
		return err
	}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- server.Serve(listener)
	}()
	if err := waitUntilHealthy(dashboardURL); err != nil {
		return err
	}
	if err := openBrowser(dashboardURL); err != nil {
		log.Printf("could not open dashboard automatically: %v; open %s", err, dashboardURL)
	}
	err = <-serveErrors
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

func dashboardURL(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("build dashboard URL: %w", err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/ui", nil
}

func waitUntilHealthy(dashboard string) error {
	healthURL := strings.TrimSuffix(dashboard, "/ui") + "/healthz"
	client := &http.Client{Timeout: 250 * time.Millisecond}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(healthURL)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("NanoGate did not become healthy at %s", healthURL)
}

func openBrowser(address string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", address)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	case "linux":
		command = exec.Command("xdg-open", address)
	default:
		return fmt.Errorf("automatic browser launch is unsupported on %s", runtime.GOOS)
	}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
