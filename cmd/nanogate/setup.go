package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/term"
	"gopkg.in/yaml.v3"
	"nanogate/internal/config"
	"nanogate/internal/firewall"
	"nanogate/internal/securestore"
	"nanogate/internal/store"
)

func setup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	configPath := fs.String("config", "", "configuration file path")
	force := fs.Bool("force", false, "replace an existing configuration")
	_ = fs.Parse(args)

	path := *configPath
	if path == "" {
		var err error
		path, err = defaultConfigPath()
		if err != nil {
			log.Fatal(err)
		}
	}
	if _, err := os.Stat(path); err == nil && !*force {
		log.Fatalf("configuration already exists at %s; use -force to replace it", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatalf("inspect configuration path: %v", err)
	}
	var previousAccounts []string
	if *force {
		if previousConfig, loadErr := config.Load(path); loadErr == nil {
			seenAccounts := make(map[string]bool)
			for _, upstream := range previousConfig.Upstreams {
				if upstream.KeychainAccount != "" && !seenAccounts[upstream.KeychainAccount] {
					previousAccounts = append(previousAccounts, upstream.KeychainAccount)
					seenAccounts[upstream.KeychainAccount] = true
				}
			}
		}
	}

	reader := bufio.NewReader(os.Stdin)
	providerName, err := promptLine(reader, os.Stdout, "First provider name (used for routing, e.g. krutrim)", "")
	if err != nil {
		log.Fatal(err)
	}
	if err := config.ValidateUpstreamName(providerName); err != nil {
		log.Fatal(err)
	}
	baseURL, err := promptLine(reader, os.Stdout, "First provider's OpenAI-compatible API base URL (omit /v1)", "")
	if err != nil {
		log.Fatal(err)
	}
	if strings.TrimSpace(baseURL) == "" {
		log.Fatal("provider base URL is required")
	}
	baseURL, err = normalizeUpstreamBaseURL(baseURL)
	if err != nil {
		log.Fatal(err)
	}
	model, err := promptLine(reader, os.Stdout, "Default model ID", "")
	if err != nil {
		log.Fatal(err)
	}
	if strings.TrimSpace(model) == "" {
		log.Fatal("model ID is required")
	}

	cfg, err := config.Load("")
	if err != nil {
		log.Fatal(err)
	}
	cfg.DataDir = dataDirForConfigPath(path)
	cfg.DefaultModel = model
	cfg.DefaultUpstream = providerName
	cfg.Upstreams = []config.Upstream{{Name: providerName, BaseURL: baseURL}}

	if err := configureModelPricing(reader, os.Stdout, &cfg, model); err != nil {
		log.Fatal(err)
	}

	apiKey, err := promptUpstreamKey(os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	account, err := newUpstreamKeychainAccount()
	if err != nil {
		log.Fatal(err)
	}
	if err := securestore.Set(account, apiKey); err != nil {
		log.Fatal(err)
	}
	cfg.Upstreams[0].KeychainAccount = account

	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		if deleteErr := securestore.Delete(account); deleteErr != nil {
			log.Printf("could not clean up unused keychain credential: %v", deleteErr)
		}
		log.Fatalf("encode configuration: %v", err)
	}
	if err := writeConfig(path, encoded); err != nil {
		if deleteErr := securestore.Delete(account); deleteErr != nil {
			log.Printf("could not clean up unused keychain credential: %v", deleteErr)
		}
		log.Fatal(err)
	}
	keyName := "setup-client-" + strings.TrimPrefix(account, "upstream-")
	s, err := store.Open(filepath.Join(cfg.DataDir, "nanogate.db"))
	if err != nil {
		log.Fatalf("configuration saved, but could not store the NanoGate client key: %v; after fixing the data directory, run `%s -name local -data-dir %q`",
			err, commandForBuild("keygen", version), cfg.DataDir)
	}
	clientKey, err := storeNanoGateAPIKey(s, keyName)
	if err != nil {
		_ = s.Close()
		log.Fatalf("configuration saved, but could not store the NanoGate client key: %v; run `%s -name local -data-dir %q`",
			err, commandForBuild("keygen", version), cfg.DataDir)
	}
	if err := s.Close(); err != nil {
		log.Fatalf("configuration and NanoGate client key were saved, but could not close the data store: %v", err)
	}
	for _, previousAccount := range previousAccounts {
		if previousAccount != account {
			if err := securestore.Delete(previousAccount); err != nil {
				log.Printf("could not remove replaced keychain credential: %v", err)
			}
		}
	}

	fmt.Printf("%s %s\n", cliSuccess("Configuration saved to"), path)
	fmt.Println("The provider API key is stored in your system keychain, not in the configuration file.")
	fmt.Printf("%s: %s\n", cliLabel("NanoGate client API key (copy now; only its hash is stored)"), clientKey)
	fmt.Println("Use this key in your client as its API key; NanoGate receives it as a Bearer token.")
	fmt.Printf("Run `%s` to launch NanoGate and open the dashboard.\n",
		setupStartCommand(path, *configPath != "", version))
}

func configureModelPricing(reader *bufio.Reader, output io.Writer, cfg *config.Config, model string) error {
	defaults, known := firewall.LookupNativePricing(model)
	defaultCurrency := "USD"
	defaultInput, defaultOutput := "", ""
	if known {
		defaultCurrency = pricingCurrency(defaults)
		defaultInput = strconv.FormatFloat(nativeInputPrice(defaults), 'f', -1, 64)
		defaultOutput = strconv.FormatFloat(nativeOutputPrice(defaults), 'f', -1, 64)
	}

	currency, err := promptLine(reader, output, "Pricing currency (USD/INR)", defaultCurrency)
	if err != nil {
		return err
	}
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency != "USD" && currency != "INR" {
		return errors.New("pricing currency must be USD or INR")
	}
	if currency == "INR" {
		fmt.Fprintf(output, "Budget conversion: 1 USD = %.2f INR (reference rate as of %s; configurable in YAML)\n",
			cfg.ExchangeRates.INRPerUSD, cfg.ExchangeRates.AsOf)
	}

	if known && currency != defaultCurrency {
		input, outputPrice, err := convertNativeDefaults(defaults, currency, cfg.ExchangeRates.INRPerUSD)
		if err != nil {
			return err
		}
		defaultInput = strconv.FormatFloat(input, 'f', -1, 64)
		defaultOutput = strconv.FormatFloat(outputPrice, 'f', -1, 64)
	}
	inputText, err := promptLine(reader, output, "Input price per million tokens (press Enter to use default)", defaultInput)
	if err != nil {
		return err
	}
	outputText, err := promptLine(reader, output, "Output price per million tokens (press Enter to use default)", defaultOutput)
	if err != nil {
		return err
	}
	if inputText == "" && outputText == "" && !known {
		fmt.Fprintln(output, "No model pricing configured; capped requests for this model will be rejected until pricing is added.")
		return nil
	}
	if inputText == "" || outputText == "" {
		return errors.New("enter both input and output prices, or leave both blank for an unpriced model")
	}
	inputPrice, err := parsePrice(inputText)
	if err != nil {
		return fmt.Errorf("input price: %w", err)
	}
	outputPrice, err := parsePrice(outputText)
	if err != nil {
		return fmt.Errorf("output price: %w", err)
	}
	if cfg.Pricing == nil {
		cfg.Pricing = make(map[string]firewall.ModelPricing)
	}
	cfg.Pricing[model] = firewall.ModelPricing{
		Currency:         currency,
		InputPerMillion:  inputPrice,
		OutputPerMillion: outputPrice,
	}
	return nil
}

func promptLine(reader *bufio.Reader, output io.Writer, label, defaultValue string) (string, error) {
	if defaultValue != "" {
		_, _ = fmt.Fprintf(output, "%s [%s]: ", label, defaultValue)
	} else {
		_, _ = fmt.Fprintf(output, "%s: ", label)
	}
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	value := strings.TrimSpace(line)
	if value == "" {
		return defaultValue, nil
	}
	return value, nil
}

func promptUpstreamKey(output io.Writer) (string, error) {
	if key := strings.TrimSpace(os.Getenv("NANOGATE_UPSTREAM_API_KEY")); key != "" {
		return key, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("provider key entry needs a terminal; alternatively set NANOGATE_UPSTREAM_API_KEY")
	}
	_, _ = fmt.Fprint(output, cliLabel("Provider API key (input hidden): "))
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	_, _ = fmt.Fprintln(output)
	if err != nil {
		return "", fmt.Errorf("read provider API key: %w", err)
	}
	key := strings.TrimSpace(string(password))
	if key == "" {
		return "", errors.New("provider API key cannot be empty")
	}
	return key, nil
}

func normalizeUpstreamBaseURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("provider URL must be an http or https base URL without embedded credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("provider base URL must not include a query or fragment")
	}
	if strings.TrimRight(parsed.Path, "/") == "/v1" {
		parsed.Path = ""
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func parsePrice(value string) (float64, error) {
	price, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || price < 0 || math.IsNaN(price) || math.IsInf(price, 0) {
		return 0, errors.New("must be a finite non-negative number")
	}
	return price, nil
}

func pricingCurrency(pricing firewall.ModelPricing) string {
	if pricing.Currency == "" {
		return "USD"
	}
	return strings.ToUpper(pricing.Currency)
}

func nativeInputPrice(pricing firewall.ModelPricing) float64 {
	if pricing.Currency == "" {
		return pricing.InputPerMillionUSD
	}
	return pricing.InputPerMillion
}

func nativeOutputPrice(pricing firewall.ModelPricing) float64 {
	if pricing.Currency == "" {
		return pricing.OutputPerMillionUSD
	}
	return pricing.OutputPerMillion
}

func convertNativeDefaults(pricing firewall.ModelPricing, targetCurrency string, inrPerUSD float64) (float64, float64, error) {
	sourceCurrency := pricingCurrency(pricing)
	input, output := nativeInputPrice(pricing), nativeOutputPrice(pricing)
	if sourceCurrency == targetCurrency {
		return input, output, nil
	}
	if inrPerUSD <= 0 || math.IsNaN(inrPerUSD) || math.IsInf(inrPerUSD, 0) {
		return 0, 0, errors.New("a valid INR-per-USD exchange rate is required to convert pricing")
	}
	if sourceCurrency == "INR" && targetCurrency == "USD" {
		return input / inrPerUSD, output / inrPerUSD, nil
	}
	if sourceCurrency == "USD" && targetCurrency == "INR" {
		return input * inrPerUSD, output * inrPerUSD, nil
	}
	return 0, 0, fmt.Errorf("cannot convert pricing from %s to %s", sourceCurrency, targetCurrency)
}

func defaultAppDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config directory: %w", err)
	}
	return filepath.Join(base, "nanogate"), nil
}

func defaultConfigPath() (string, error) {
	dir, err := defaultAppDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

func dataDirForConfigPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "data")
}

func setupStartCommand(configPath string, explicitConfig bool, buildVersion string) string {
	if buildVersion != "dev" {
		return commandForBuild("start", buildVersion)
	}
	if !explicitConfig {
		return "go run ./cmd/nanogate start"
	}
	if filepath.Clean(configPath) == filepath.Join("nanogate", "dev", "config.yaml") {
		return "make dev"
	}
	return fmt.Sprintf("go run ./cmd/nanogate start -config %q", configPath)
}

func configuredDataDir() (string, error) {
	path, err := defaultConfigPath()
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		cfg, loadErr := config.Load(path)
		if loadErr != nil {
			return "", loadErr
		}
		if cfg.DataDir != "" {
			return cfg.DataDir, nil
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect NanoGate configuration: %w", statErr)
	}
	return "./data", nil
}

func writeConfig(path string, contents []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".nanogate-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("secure temporary config: %w", err)
	}
	if _, err := tmp.Write(contents); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("install config: %w", err)
	}
	return nil
}
