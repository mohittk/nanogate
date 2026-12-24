package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nanogate/internal/config"
)

func reset(args []string) {
	if err := resetLocalState(args, os.Stdout, systemUpstreamCredentialStore{}, confirmReset); err != nil {
		fmt.Fprintln(os.Stderr, cliWarning(err.Error()))
		os.Exit(1)
	}
}

func resetLocalState(
	args []string,
	output io.Writer,
	credentials upstreamCredentialStore,
	confirm func(io.Writer) (bool, error),
) error {
	flags := flag.NewFlagSet("reset", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configPath := flags.String("config", "", "YAML configuration path")
	dataDir := flags.String("data-dir", "", "SQLite data directory override")
	yes := flags.Bool("yes", false, "confirm deleting NanoGate data without prompting")
	if err := flags.Parse(args); err != nil {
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

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if _, err := os.Stat(*configPath); err != nil {
		return fmt.Errorf("inspect configuration: %w", err)
	}
	resolvedDataDir := cfg.DataDir
	if *dataDir != "" {
		resolvedDataDir = *dataDir
	}
	databasePath := filepath.Join(resolvedDataDir, "nanogate.db")
	accounts := uniqueUpstreamAccounts(cfg.Upstreams)

	fmt.Fprintln(output, cliWarning("This permanently removes NanoGate's local data."))
	fmt.Fprintf(output, "%s %s\n", cliLabel("Configuration:"), *configPath)
	fmt.Fprintf(output, "%s %s\n", cliLabel("Database:"), databasePath)
	fmt.Fprintf(output, "%s %d\n", cliLabel("Provider credentials:"), len(accounts))
	fmt.Fprintln(output, cliInstruction("The database includes request history, sessions, budgets, cache, and NanoGate client keys."))
	fmt.Fprintln(output, cliInstruction("Stop NanoGate first. After reset, run `nanogate setup` and enter your provider details again."))
	if !*yes {
		confirmed, err := confirm(output)
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Fprintln(output, cliInstruction("Reset cancelled. No data was removed."))
			return nil
		}
	}

	var failures []error
	for _, account := range accounts {
		if err := credentials.Delete(account); err != nil {
			failures = append(failures, fmt.Errorf("delete provider credential %q: %w", account, err))
		}
	}
	for _, path := range []string{
		databasePath,
		databasePath + "-wal",
		databasePath + "-shm",
		databasePath + "-journal",
		*configPath,
	} {
		if err := removeResetFile(path); err != nil {
			failures = append(failures, err)
		}
	}
	if err := errors.Join(failures...); err != nil {
		return fmt.Errorf("reset incomplete: %w", err)
	}
	fmt.Fprintln(output, cliSuccess("Reset complete."))
	fmt.Fprintln(output, cliInstruction("Next: run `nanogate setup` to configure NanoGate again."))
	return nil
}

func uniqueUpstreamAccounts(upstreams []config.Upstream) []string {
	seen := make(map[string]bool, len(upstreams))
	accounts := make([]string, 0, len(upstreams))
	for _, upstream := range upstreams {
		account := upstream.KeychainAccount
		if account != "" && !seen[account] {
			accounts = append(accounts, account)
			seen[account] = true
		}
	}
	return accounts
}

func removeResetFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %q: %w", path, err)
	}
	return nil
}

func confirmReset(output io.Writer) (bool, error) {
	fmt.Fprint(output, cliWarning("Type RESET to continue; anything else cancels: "))
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("read reset confirmation: %w", err)
	}
	return strings.TrimSpace(line) == "RESET", nil
}
