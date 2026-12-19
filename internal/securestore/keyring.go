package securestore

import (
	"errors"
	"fmt"
	"strings"

	"github.com/zalando/go-keyring"
)

const serviceName = "NanoGate"

func Set(account, secret string) error {
	if strings.TrimSpace(account) == "" {
		return errors.New("keychain account is required")
	}
	if secret == "" {
		return errors.New("secret is required")
	}
	if err := keyring.Set(serviceName, account, secret); err != nil {
		return fmt.Errorf("save credential to system keychain: %w", err)
	}
	return nil
}

func Get(account string) (string, error) {
	if strings.TrimSpace(account) == "" {
		return "", errors.New("keychain account is required")
	}
	secret, err := keyring.Get(serviceName, account)
	if err != nil {
		return "", fmt.Errorf("read credential from system keychain: %w", err)
	}
	return secret, nil
}

func Delete(account string) error {
	if strings.TrimSpace(account) == "" {
		return errors.New("keychain account is required")
	}
	if err := keyring.Delete(serviceName, account); err != nil {
		return fmt.Errorf("delete credential from system keychain: %w", err)
	}
	return nil
}
