package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
	"nanogate/internal/config"
	"nanogate/internal/securestore"
)

type upstreamCredentialStore interface {
	Set(account, secret string) error
	Delete(account string) error
}

type systemUpstreamCredentialStore struct{}

func (systemUpstreamCredentialStore) Set(account, secret string) error {
	return securestore.Set(account, secret)
}

func (systemUpstreamCredentialStore) Delete(account string) error {
	return securestore.Delete(account)
}

type upstreamConfigDocument struct {
	document  *yaml.Node
	root      *yaml.Node
	sequence  *yaml.Node
	config    config.Config
	upstreams []config.Upstream
}

func provider(args []string) {
	reader := bufio.NewReader(os.Stdin)
	promptValue := func(output io.Writer, label, defaultValue string) (string, error) {
		return promptLine(reader, output, label, defaultValue)
	}
	if err := manageUpstreamCommand(args, os.Stdout, systemUpstreamCredentialStore{}, promptUpstreamKey, promptValue); err != nil {
		fmt.Fprintln(os.Stderr, cliWarning(err.Error()))
		os.Exit(1)
	}
}

func manageUpstreamCommand(
	args []string,
	output io.Writer,
	credentials upstreamCredentialStore,
	promptKey func(io.Writer) (string, error),
	promptValue func(io.Writer, string, string) (string, error),
) error {
	if len(args) == 0 {
		return errors.New("usage: nanogate provider add|update|list|remove|default")
	}
	operation := args[0]
	switch operation {
	case "add", "update", "list", "remove", "default":
	default:
		return fmt.Errorf("unknown provider operation %q", operation)
	}

	flags := flag.NewFlagSet("provider "+operation, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configPath := flags.String("config", "", "YAML configuration path")
	name := flags.String("name", "", "provider name")
	newName := flags.String("new-name", "", "rename provider")
	baseURL := flags.String("url", "", "OpenAI-compatible provider base URL")
	makeDefault := flags.Bool("default", false, "make this the default provider")
	rotateKey := flags.Bool("rotate-key", false, "replace the provider API key using hidden input")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *configPath == "" {
		var err error
		*configPath, err = defaultConfigPath()
		if err != nil {
			return err
		}
	}

	file, err := readUpstreamConfig(*configPath)
	if err != nil {
		return err
	}

	switch operation {
	case "add":
		if *name == "" {
			*name, err = promptValue(output, "Provider name", "")
			if err != nil {
				return fmt.Errorf("read provider name: %w", err)
			}
		}
		if *baseURL == "" {
			*baseURL, err = promptValue(output, "OpenAI-compatible API base URL", "")
			if err != nil {
				return fmt.Errorf("read provider base URL: %w", err)
			}
		}
		return addUpstream(file, *configPath, *name, *baseURL, *makeDefault, output, credentials, promptKey)
	case "update":
		return updateUpstream(file, *configPath, *name, *newName, *baseURL, *makeDefault, *rotateKey, output, credentials, promptKey)
	case "list":
		return listUpstreams(file, output)
	case "remove":
		return removeUpstream(file, *configPath, *name, output, credentials)
	case "default":
		return setDefaultUpstream(file, *configPath, *name, output)
	default:
		return fmt.Errorf("unknown provider operation %q", operation)
	}
}

func addUpstream(
	file *upstreamConfigDocument,
	path, name, rawURL string,
	makeDefault bool,
	output io.Writer,
	credentials upstreamCredentialStore,
	promptKey func(io.Writer) (string, error),
) error {
	if err := config.ValidateUpstreamName(name); err != nil {
		return err
	}
	if _, found := upstreamIndex(file.upstreams, name); found {
		return fmt.Errorf("provider %q already exists", name)
	}
	normalizedURL, err := normalizeUpstreamBaseURL(rawURL)
	if err != nil {
		return err
	}
	key, err := promptKey(output)
	if err != nil {
		return err
	}
	account, err := newUpstreamKeychainAccount()
	if err != nil {
		return err
	}
	if err := credentials.Set(account, key); err != nil {
		return err
	}

	file.ensureSequence()
	upstream := config.Upstream{Name: name, BaseURL: normalizedURL, KeychainAccount: account}
	node, err := upstreamYAMLNode(upstream)
	if err != nil {
		return cleanupNewUpstreamCredential(credentials, account, err)
	}
	file.sequence.Content = append(file.sequence.Content, node)
	file.upstreams = append(file.upstreams, upstream)
	if makeDefault || len(file.upstreams) == 1 {
		setMappingString(file.root, "default_upstream", name)
		file.config.DefaultUpstream = name
	}
	if err := file.save(path); err != nil {
		return cleanupNewUpstreamCredential(credentials, account, err)
	}
	fmt.Fprintln(output, cliSuccess(fmt.Sprintf("Added provider %q.", name)))
	return nil
}

func updateUpstream(
	file *upstreamConfigDocument,
	path, name, newName, rawURL string,
	makeDefault, rotateKey bool,
	output io.Writer,
	credentials upstreamCredentialStore,
	promptKey func(io.Writer) (string, error),
) error {
	if err := config.ValidateUpstreamName(name); err != nil {
		return err
	}
	index, found := upstreamIndex(file.upstreams, name)
	if !found {
		return fmt.Errorf("provider %q does not exist", name)
	}
	if rawURL == "" && newName == "" && !makeDefault && !rotateKey {
		return errors.New("provide -url, -new-name, -rotate-key, or -default")
	}
	if newName != "" {
		if err := config.ValidateUpstreamName(newName); err != nil {
			return err
		}
		if newName != name {
			if _, found := upstreamIndex(file.upstreams, newName); found {
				return fmt.Errorf("provider %q already exists", newName)
			}
		}
	}

	upstream := file.upstreams[index]
	node := file.sequence.Content[index]
	currentDefault := effectiveDefaultUpstream(file.config.DefaultUpstream, file.upstreams)
	renamed := newName != "" && newName != name
	if newName != "" {
		setMappingString(node, "name", newName)
		upstream.Name = newName
		if currentDefault == name {
			setMappingString(file.root, "default_upstream", newName)
			file.config.DefaultUpstream = newName
		}
	}
	if rawURL != "" {
		normalizedURL, err := normalizeUpstreamBaseURL(rawURL)
		if err != nil {
			return err
		}
		setMappingString(node, "base_url", normalizedURL)
		upstream.BaseURL = normalizedURL
	}

	newAccount := ""
	oldAccount := ""
	if rotateKey {
		key, err := promptKey(output)
		if err != nil {
			return err
		}
		newAccount, err = newUpstreamKeychainAccount()
		if err != nil {
			return err
		}
		if err := credentials.Set(newAccount, key); err != nil {
			return err
		}
		oldAccount = upstream.KeychainAccount
		upstream.KeychainAccount = newAccount
		removeMappingKey(node, "api_key")
		setMappingString(node, "keychain_account", newAccount)
	}
	if makeDefault {
		defaultName := name
		if newName != "" {
			defaultName = newName
		}
		setMappingString(file.root, "default_upstream", defaultName)
		file.config.DefaultUpstream = defaultName
	}
	file.upstreams[index] = upstream
	if err := file.save(path); err != nil {
		if newAccount != "" {
			return cleanupNewUpstreamCredential(credentials, newAccount, err)
		}
		return err
	}
	if oldAccount != "" && !upstreamAccountReferenced(file.upstreams, oldAccount) {
		if err := credentials.Delete(oldAccount); err != nil {
			return fmt.Errorf("provider %q updated, but could not remove its previous keychain credential: %w", name, err)
		}
	}
	if renamed {
		fmt.Fprintln(output, cliSuccess(fmt.Sprintf("Renamed provider %q to %q.", name, newName)))
	} else {
		fmt.Fprintln(output, cliSuccess(fmt.Sprintf("Updated provider %q.", name)))
	}
	return nil
}

func listUpstreams(file *upstreamConfigDocument, output io.Writer) error {
	if len(file.upstreams) == 0 {
		fmt.Fprintln(output, cliInstruction("No providers configured."))
		return nil
	}
	defaultName := effectiveDefaultUpstream(file.config.DefaultUpstream, file.upstreams)
	fmt.Fprintln(output, cliHeader("Providers"))
	headers := []string{"Name", "API base URL", "Default", "API key"}
	rows := make([][]string, 0, len(file.upstreams))
	for index, upstream := range file.upstreams {
		name := configuredUpstreamName(upstream, index)
		isDefault := "No"
		if name == defaultName {
			isDefault = "Yes"
		}
		keyStatus := "Not configured"
		if upstream.APIKey != "" || upstream.KeychainAccount != "" {
			keyStatus = "Configured"
		}
		rows = append(rows, []string{
			name,
			displayUpstreamURL(upstream.BaseURL),
			isDefault,
			keyStatus,
		})
	}
	writeProviderTable(output, headers, rows)
	return nil
}

func writeProviderTable(output io.Writer, headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for index, header := range headers {
		widths[index] = len(header)
	}
	for _, row := range rows {
		for index, value := range row {
			if len(value) > widths[index] {
				widths[index] = len(value)
			}
		}
	}

	writeBorder := func() {
		fmt.Fprint(output, "+")
		for _, width := range widths {
			fmt.Fprintf(output, "%s+", strings.Repeat("-", width+2))
		}
		fmt.Fprintln(output)
	}
	writeRow := func(values []string, header bool) {
		fmt.Fprint(output, "|")
		for index, value := range values {
			if header {
				fmt.Fprintf(output, " %s%s |", cliLabel(value), strings.Repeat(" ", widths[index]-len(value)))
			} else {
				fmt.Fprintf(output, " %-*s |", widths[index], value)
			}
		}
		fmt.Fprintln(output)
	}

	writeBorder()
	writeRow(headers, true)
	writeBorder()
	for _, row := range rows {
		writeRow(row, false)
	}
	writeBorder()
}

func removeUpstream(
	file *upstreamConfigDocument,
	path, name string,
	output io.Writer,
	credentials upstreamCredentialStore,
) error {
	if err := config.ValidateUpstreamName(name); err != nil {
		return err
	}
	index, found := upstreamIndex(file.upstreams, name)
	if !found {
		return fmt.Errorf("provider %q does not exist", name)
	}
	if len(file.upstreams) == 1 {
		return errors.New("cannot remove the last configured provider")
	}

	removed := file.upstreams[index]
	defaultName := effectiveDefaultUpstream(file.config.DefaultUpstream, file.upstreams)
	file.sequence.Content = append(file.sequence.Content[:index], file.sequence.Content[index+1:]...)
	file.upstreams = append(file.upstreams[:index], file.upstreams[index+1:]...)
	if defaultName == name {
		nextDefault := configuredUpstreamName(file.upstreams[0], 0)
		setMappingString(file.root, "default_upstream", nextDefault)
		file.config.DefaultUpstream = nextDefault
	}
	if err := file.save(path); err != nil {
		return err
	}
	if removed.KeychainAccount != "" && !upstreamAccountReferenced(file.upstreams, removed.KeychainAccount) {
		if err := credentials.Delete(removed.KeychainAccount); err != nil {
			return fmt.Errorf("provider %q removed, but could not remove its keychain credential: %w", name, err)
		}
	}
	fmt.Fprintln(output, cliSuccess(fmt.Sprintf("Removed provider %q.", name)))
	return nil
}

func setDefaultUpstream(file *upstreamConfigDocument, path, name string, output io.Writer) error {
	if err := config.ValidateUpstreamName(name); err != nil {
		return err
	}
	if _, found := upstreamIndex(file.upstreams, name); !found {
		return fmt.Errorf("provider %q does not exist", name)
	}
	setMappingString(file.root, "default_upstream", name)
	if err := file.save(path); err != nil {
		return err
	}
	fmt.Fprintln(output, cliSuccess(fmt.Sprintf("Default provider is now %q.", name)))
	return nil
}

func readUpstreamConfig(path string) (*upstreamConfigDocument, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse configuration: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("configuration must contain a YAML mapping")
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	root := document.Content[0]
	sequence := mappingValue(root, "upstreams")
	if sequence != nil && sequence.Kind != yaml.SequenceNode {
		return nil, errors.New("configuration providers must be a YAML list")
	}
	var upstreams []config.Upstream
	if sequence != nil {
		if err := sequence.Decode(&upstreams); err != nil {
			return nil, fmt.Errorf("parse configured providers: %w", err)
		}
	}
	if err := validateUpstreamEntries(upstreams); err != nil {
		return nil, err
	}
	return &upstreamConfigDocument{
		document:  &document,
		root:      root,
		sequence:  sequence,
		config:    cfg,
		upstreams: upstreams,
	}, nil
}

func validateUpstreamEntries(upstreams []config.Upstream) error {
	seen := make(map[string]bool, len(upstreams))
	for index, upstream := range upstreams {
		name := configuredUpstreamName(upstream, index)
		if err := config.ValidateUpstreamName(name); err != nil {
			return fmt.Errorf("invalid configured provider name: %w", err)
		}
		if seen[name] {
			return fmt.Errorf("duplicate provider name %q", name)
		}
		seen[name] = true
	}
	return nil
}

func configuredUpstreamName(upstream config.Upstream, index int) string {
	if upstream.Name == "" && index == 0 {
		return "default"
	}
	return upstream.Name
}

func effectiveDefaultUpstream(configuredDefault string, upstreams []config.Upstream) string {
	if configuredDefault != "" {
		return configuredDefault
	}
	if len(upstreams) == 0 {
		return "default"
	}
	return configuredUpstreamName(upstreams[0], 0)
}

func upstreamIndex(upstreams []config.Upstream, name string) (int, bool) {
	for index, upstream := range upstreams {
		if configuredUpstreamName(upstream, index) == name {
			return index, true
		}
	}
	return 0, false
}

func upstreamAccountReferenced(upstreams []config.Upstream, account string) bool {
	for _, upstream := range upstreams {
		if upstream.KeychainAccount == account {
			return true
		}
	}
	return false
}

func displayUpstreamURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "<redacted URL>"
	}
	return parsed.String()
}

func (file *upstreamConfigDocument) ensureSequence() {
	if file.sequence != nil {
		return
	}
	file.sequence = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	setMappingNode(file.root, "upstreams", file.sequence)
}

func (file *upstreamConfigDocument) save(path string) error {
	data, err := yaml.Marshal(file.document)
	if err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	if err := writeConfig(path, data); err != nil {
		return err
	}
	return nil
}

func upstreamYAMLNode(upstream config.Upstream) (*yaml.Node, error) {
	data, err := yaml.Marshal(upstream)
	if err != nil {
		return nil, fmt.Errorf("encode provider: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse encoded provider: %w", err)
	}
	if len(document.Content) != 1 {
		return nil, errors.New("encoded provider has an invalid YAML shape")
	}
	return document.Content[0], nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			return mapping.Content[index+1]
		}
	}
	return nil
}

func setMappingString(mapping *yaml.Node, key, value string) {
	node := mappingValue(mapping, key)
	if node == nil {
		node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
		setMappingNode(mapping, key, node)
		return
	}
	node.Kind = yaml.ScalarNode
	node.Tag = "!!str"
	node.Value = value
	node.Content = nil
}

func setMappingNode(mapping *yaml.Node, key string, value *yaml.Node) {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			mapping.Content[index+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		value)
}

func removeMappingKey(mapping *yaml.Node, key string) {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
			return
		}
	}
}

func newUpstreamKeychainAccount() (string, error) {
	randomBytes := make([]byte, 8)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", fmt.Errorf("create keychain reference: %w", err)
	}
	return "upstream-" + hex.EncodeToString(randomBytes), nil
}

func cleanupNewUpstreamCredential(credentials upstreamCredentialStore, account string, cause error) error {
	if err := credentials.Delete(account); err != nil {
		return fmt.Errorf("%w (could not remove unused keychain credential: %v)", cause, err)
	}
	return cause
}
