package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"nanogate/internal/config"
	"nanogate/internal/store"
)

func session(args []string) {
	if len(args) == 0 {
		printSessionUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "start":
		startSession(args[1:])
	case "report":
		reportSession(args[1:])
	case "end":
		endSession(args[1:])
	default:
		printSessionUsage()
		os.Exit(2)
	}
}

func startSession(args []string) {
	fs := flag.NewFlagSet("session start", flag.ExitOnError)
	name := fs.String("name", "", "task session name")
	budgetUSD := fs.Float64("budget-usd", 0, "maximum estimated spend in USD")
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	configPath := fs.String("config", "", "YAML configuration path")
	baseURL := fs.String("base-url", "", "OpenAI-compatible API base URL, including /v1")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		log.Fatal("session start does not accept positional arguments")
	}
	if strings.TrimSpace(*name) == "" {
		log.Fatal("session start requires -name")
	}
	if math.IsNaN(*budgetUSD) || math.IsInf(*budgetUSD, 0) || *budgetUSD <= 0 {
		log.Fatal("-budget-usd must be a positive finite amount")
	}

	cfg, err := loadSessionConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	resolvedDataDir := *dataDir
	if resolvedDataDir == "" {
		resolvedDataDir = cfg.DataDir
	}
	if resolvedDataDir == "" {
		resolvedDataDir = "./data"
	}
	resolvedDataDir, err = filepath.Abs(resolvedDataDir)
	if err != nil {
		log.Fatal(err)
	}
	endpoint := *baseURL
	if endpoint == "" {
		dashboard, err := dashboardURL(cfg.Address)
		if err != nil {
			log.Fatal(err)
		}
		endpoint = strings.TrimSuffix(dashboard, "/ui") + "/v1"
	}
	parsedEndpoint, err := url.ParseRequestURI(endpoint)
	if err != nil || (parsedEndpoint.Scheme != "http" && parsedEndpoint.Scheme != "https") ||
		parsedEndpoint.Host == "" || !strings.HasSuffix(strings.TrimRight(parsedEndpoint.Path, "/"), "/v1") {
		log.Fatal("-base-url must be an absolute http or https URL ending in /v1")
	}

	idBytes := make([]byte, 12)
	keyBytes := make([]byte, 32)
	if _, err := rand.Read(idBytes); err != nil {
		log.Fatal(err)
	}
	if _, err := rand.Read(keyBytes); err != nil {
		log.Fatal(err)
	}
	sessionID := "task-" + hex.EncodeToString(idBytes)
	apiKey := "ng-" + hex.EncodeToString(keyBytes)
	keyHash := sha256.Sum256([]byte(apiKey))

	s, err := store.Open(filepath.Join(resolvedDataDir, "nanogate.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateTaskSession(context.Background(), sessionID, strings.TrimSpace(*name),
		hex.EncodeToString(keyHash[:]), *budgetUSD); err != nil {
		log.Fatal(err)
	}

	fmt.Println("Task session created")
	fmt.Printf("ID: %s\n", sessionID)
	fmt.Printf("Name: %s\n", strings.TrimSpace(*name))
	fmt.Printf("Budget cap: $%.6f USD\n", *budgetUSD)
	fmt.Printf("Data directory: %s\n", resolvedDataDir)
	fmt.Printf("API base URL: %s\n", endpoint)
	fmt.Printf("NanoGate API key (copy now; it is not stored in plain text): %s\n", apiKey)
	fmt.Println("Use this key as your client's API key; it is sent as a Bearer token and is scoped to this task.")
	fmt.Println("Configure your OpenAI-compatible agent to use this URL and key.")
	fmt.Printf("Receipt: nanogate session report %s (use the same -data-dir or -config if customized)\n", sessionID)
	fmt.Printf("Revoke key: nanogate session end %s (use the same -data-dir or -config if customized)\n", sessionID)
	fmt.Println("The receipt contains usage and policy metadata, not prompt or response text.")
}

func reportSession(args []string) {
	fs := flag.NewFlagSet("session report", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	configPath := fs.String("config", "", "YAML configuration path")
	asJSON := fs.Bool("json", false, "print the receipt as JSON")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: nanogate session report [-data-dir ./data] [-json] <session-id>")
	}
	s := openSessionStore(*dataDir, *configPath)
	defer s.Close()
	report, err := s.SessionReport(context.Background(), fs.Arg(0))
	if err != nil {
		if err == sql.ErrNoRows {
			log.Fatalf("task session %q was not found", fs.Arg(0))
		}
		log.Fatal(err)
	}
	if *asJSON {
		encoded, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(string(encoded))
		return
	}
	fmt.Printf("Task session receipt\n")
	fmt.Printf("Name: %s\n", report.Name)
	fmt.Printf("ID: %s\n", report.SessionID)
	fmt.Printf("Status: %s\n", report.Status)
	fmt.Printf("Budget cap: $%.6f USD\n", report.BudgetUSD)
	fmt.Printf("Estimated spend: $%.6f USD\n", report.SpendUSD)
	fmt.Printf("Remaining budget: $%.6f USD\n", report.RemainingUSD)
	fmt.Printf("Requests: %d\n", report.RequestCount)
	fmt.Printf("Cache hits: %d\n", report.CacheHits)
	fmt.Printf("Loop-breaker events: %d\n", report.LoopBreakerEvents)
	fmt.Printf("Blocked requests: %d\n", report.BlockedRequests)
	fmt.Printf("Unpriced requests: %d\n", report.UnpricedRequests)
	fmt.Printf("Provider-reported tokens: input %d, output %d\n",
		report.ProviderInputTokens, report.ProviderOutputTokens)
	fmt.Printf("Estimated tokens: input %d, output %d\n",
		report.EstimatedInputTokens, report.EstimatedOutputTokens)
	fmt.Printf("Started: %s\n", report.CreatedAt.Format("2006-01-02 15:04:05 MST"))
	if report.EndedAt != nil {
		fmt.Printf("Ended: %s\n", report.EndedAt.Format("2006-01-02 15:04:05 MST"))
	}
	fmt.Println("Spend is NanoGate's estimate, not a provider invoice.")
}

func endSession(args []string) {
	fs := flag.NewFlagSet("session end", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	configPath := fs.String("config", "", "YAML configuration path")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: nanogate session end [-data-dir ./data] <session-id>")
	}
	s := openSessionStore(*dataDir, *configPath)
	defer s.Close()
	found, err := s.EndTaskSession(context.Background(), fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	if !found {
		log.Fatalf("task session %q was not found", fs.Arg(0))
	}
	fmt.Printf("Task session key revoked: %s\n", fs.Arg(0))
}

func openSessionStore(dataDir, configPath string) *store.Store {
	resolvedDataDir := dataDir
	if resolvedDataDir == "" {
		cfg, err := loadSessionConfig(configPath)
		if err != nil {
			log.Fatal(err)
		}
		resolvedDataDir = cfg.DataDir
	}
	if resolvedDataDir == "" {
		resolvedDataDir = "./data"
	}
	s, err := store.Open(filepath.Join(resolvedDataDir, "nanogate.db"))
	if err != nil {
		log.Fatal(err)
	}
	return s
}

func loadSessionConfig(configPath string) (config.Config, error) {
	if configPath == "" {
		path, err := defaultConfigPath()
		if err != nil {
			return config.Config{}, err
		}
		if _, err := os.Stat(path); err == nil {
			configPath = path
		} else if !os.IsNotExist(err) {
			return config.Config{}, fmt.Errorf("inspect NanoGate configuration: %w", err)
		}
	}
	return config.Load(configPath)
}

func printSessionUsage() {
	fmt.Println("Usage:")
	fmt.Println("  nanogate session start -name \"task name\" -budget-usd 0.50 [-config path] [-data-dir path]")
	fmt.Println("  nanogate session report [-json] [-config path] [-data-dir path] <session-id>")
	fmt.Println("  nanogate session end [-config path] [-data-dir path] <session-id>")
}
