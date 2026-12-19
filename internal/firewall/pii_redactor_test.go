package firewall

import (
	"strings"
	"testing"
)

func TestPIIRedactorMasksAndUnmasks(t *testing.T) {
	redactor := NewPIIRedactor(true)
	original := "Email alice@example.com, card 4242 4242 4242 4242, token ghp_abcdefghijklmnopqrst"
	redacted := redactor.Redact(original)
	for _, secret := range []string{"alice@example.com", "4242 4242 4242 4242", "ghp_abcdefghijklmnopqrst"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret reached redacted text: %s", redacted)
		}
	}
	unmasked := redactor.Unmask(redacted)
	if unmasked != original {
		t.Fatalf("unmask = %q, want %q", unmasked, original)
	}
}

func TestPIIRedactorRejectsInvalidCard(t *testing.T) {
	redactor := NewPIIRedactor(true)
	text := "number 1234 5678 901"
	if redactor.Redact(text) != text {
		t.Fatal("invalid Luhn card should not be masked")
	}
}
