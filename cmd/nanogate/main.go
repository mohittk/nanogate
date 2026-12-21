package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"nanogate/internal/config"
	"nanogate/internal/proxy"
	"nanogate/internal/securestore"
	"nanogate/internal/store"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:], false)
	case "setup":
		setup(os.Args[2:])
	case "start":
		start(os.Args[2:])
	case "version":
		fmt.Println(version)
	case "keygen":
		keygen(os.Args[2:])
	case "stats":
		stats(os.Args[2:])
	case "replay":
		replay(os.Args[2:])
	case "session":
		session(os.Args[2:])
	default:
		printUsage()
		os.Exit(2)
	}
}

func serve(args []string, openUI bool) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := fs.String("config", "", "YAML configuration path")
	address := fs.String("address", "", "listen address")
	upstream := fs.String("upstream", "", "OpenAI-compatible upstream base URL")
	apiKey := fs.String("upstream-api-key", "", "upstream API key")
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	_ = fs.Parse(args)

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if *address != "" {
		cfg.Address = *address
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
	}
	var upstreamConfig config.Upstream
	if len(cfg.Upstreams) > 0 {
		upstreamConfig = cfg.Upstreams[0]
	}
	baseURL := *upstream
	if baseURL == "" {
		baseURL = upstreamConfig.BaseURL
	}
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8081"
	}
	key := *apiKey
	if key == "" {
		key = os.Getenv("NANOGATE_UPSTREAM_API_KEY")
	}
	if key == "" {
		key = upstreamConfig.APIKey
	}
	if key == "" && upstreamConfig.KeychainAccount != "" {
		key, err = securestore.Get(upstreamConfig.KeychainAccount)
		if err != nil {
			log.Fatal(err)
		}
	}

	dbPath := filepath.Join(cfg.DataDir, "nanogate.db")
	s, err := store.Open(dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	hasVirtualKeys, err := s.HasActiveVirtualKeys(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	hasConfiguredKey := false
	for _, configuredKey := range cfg.APIKeys {
		if strings.TrimSpace(configuredKey) != "" {
			hasConfiguredKey = true
			break
		}
	}
	if !hasConfiguredKey && !hasVirtualKeys {
		keygenCommand := commandForBuild("keygen", version) + " -name local"
		if *dataDir != "" {
			keygenCommand += fmt.Sprintf(" -data-dir %q", *dataDir)
		} else if *configPath != "" {
			keygenCommand += fmt.Sprintf(" -config %q", *configPath)
		} else {
			keygenCommand += fmt.Sprintf(" -data-dir %q", cfg.DataDir)
		}
		if !isLoopbackAddress(cfg.Address) {
			log.Fatalf("refusing non-loopback listen address without a NanoGate API key; run `%s`", keygenCommand)
		}
		log.Fatalf("no active NanoGate API key found; run `%s`", keygenCommand)
	}

	h := proxy.NewHandler(baseURL, key, s)
	h.RequireAPIKey = true
	h.APIKeys = cfg.APIKeys
	h.Pricing = cfg.Pricing
	h.INRPerUSD = cfg.ExchangeRates.INRPerUSD
	h.DefaultModel = cfg.DefaultModel
	h.PIIEnabled = cfg.PII.Enabled
	h.CacheEnabled = cfg.Cache.Enabled
	if cfg.Cache.Similarity > 0 {
		h.CacheSimilarity = cfg.Cache.Similarity
	}

	log.Printf("NanoGate listening on %s; upstream=%s", cfg.Address, baseURL)
	if err := runServer(cfg.Address, h.Routes(), openUI); err != nil {
		log.Fatal(err)
	}
}

func isLoopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func keygen(args []string) {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	name := fs.String("name", "default", "virtual key name")
	configPath := fs.String("config", "", "YAML configuration path")
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	_ = fs.Parse(args)

	resolvedDataDir := *dataDir
	var err error
	if resolvedDataDir == "" {
		if *configPath != "" {
			cfg, loadErr := config.Load(*configPath)
			if loadErr != nil {
				log.Fatal(loadErr)
			}
			resolvedDataDir = cfg.DataDir
		} else {
			resolvedDataDir, err = configuredDataDir()
			if err != nil {
				log.Fatal(err)
			}
		}
	}
	s, err := store.Open(filepath.Join(resolvedDataDir, "nanogate.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	rawKey, err := storeNanoGateAPIKey(s, *name)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(rawKey)
}

func storeNanoGateAPIKey(s *store.Store, name string) (string, error) {
	rawKey, keyHash, err := generateNanoGateAPIKey()
	if err != nil {
		return "", err
	}
	if err := s.AddVirtualKey(context.Background(), name, keyHash); err != nil {
		return "", fmt.Errorf("store NanoGate API key: %w", err)
	}
	return rawKey, nil
}

func generateNanoGateAPIKey() (string, string, error) {
	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", "", fmt.Errorf("generate NanoGate API key: %w", err)
	}
	rawKey := "ng-" + hex.EncodeToString(randomBytes)
	hash := sha256.Sum256([]byte(rawKey))
	return rawKey, hex.EncodeToString(hash[:]), nil
}

func stats(args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	dataDir := fs.String("data-dir", "", "SQLite data directory")
	_ = fs.Parse(args)
	resolvedDataDir := *dataDir
	var err error
	if resolvedDataDir == "" {
		resolvedDataDir, err = configuredDataDir()
		if err != nil {
			log.Fatal(err)
		}
	}
	s, err := store.Open(filepath.Join(resolvedDataDir, "nanogate.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	value, err := s.Stats(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(encoded))
}

func replay(args []string) {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:8080/v1/chat/completions", "NanoGate chat completions URL")
	model := fs.String("model", "", "model (defaults to setup model)")
	configPath := fs.String("config", "", "YAML configuration path")
	prompt := fs.String("prompt", "", "prompt text")
	apiKey := fs.String("api-key", os.Getenv("NANOGATE_API_KEY"), "NanoGate virtual API key")
	_ = fs.Parse(args)

	if *prompt == "" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			log.Fatal(err)
		}
		*prompt = strings.TrimSpace(string(data))
	}
	if *prompt == "" {
		log.Fatal("replay prompt is required")
	}
	if strings.TrimSpace(*apiKey) == "" {
		log.Fatal("NanoGate API key required; set NANOGATE_API_KEY or pass -api-key")
	}
	if *model == "" {
		path := *configPath
		if path == "" {
			var err error
			path, err = defaultConfigPath()
			if err != nil {
				log.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				path = ""
			}
		}
		if path != "" {
			cfg, err := config.Load(path)
			if err != nil {
				log.Fatal(err)
			}
			*model = cfg.DefaultModel
		}
		if *model == "" {
			*model = "gpt-4o-mini"
		}
	}
	message := map[string]any{"role": "user", "content": *prompt}
	payload := map[string]any{
		"model":    *model,
		"stream":   false,
		"messages": []map[string]any{message},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Session-ID", "cli-replay")
	request.Header.Set("X-Cache-Control", "force-refresh")
	if *apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+*apiKey)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		log.Fatal(err)
	}
	defer response.Body.Close()
	result, err := io.ReadAll(response.Body)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s: %s\n", cliLabel("status"), cliHTTPStatus(response.StatusCode))
	fmt.Println(string(result))
}

func printUsage() {
	fmt.Println(cliHeader("NanoGate"))
	fmt.Println(cliHeader("Usage:"))
	fmt.Println("  nanogate setup [-config path] [-force]")
	fmt.Println("  nanogate start [-config path] [-address :8080]")
	fmt.Println("  nanogate version")
	fmt.Println("  nanogate serve [-config path] [-address :8080] [-upstream URL]")
	fmt.Println("  nanogate keygen [-name default] [-config path] [-data-dir ./data]")
	fmt.Println("  nanogate stats [-data-dir ./data]")
	fmt.Println("  nanogate replay [-url URL] [-model gpt-4o-mini] [-prompt text] [-api-key key]")
	fmt.Println("  nanogate session start|report|end")
}
