package firewall

import (
	"regexp"
	"strings"
)

type PIIRedactor struct {
	enabled       bool
	values        map[string]string
	counts        map[string]int
	streamPending string
}

var (
	emailPattern   = regexp.MustCompile(`[A-Za-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+`)
	panPattern     = regexp.MustCompile(`\b[A-Z]{5}[0-9]{4}[A-Z]\b`)
	aadhaarPattern = regexp.MustCompile(`\b[0-9]{4}\s?[0-9]{4}\s?[0-9]{4}\b`)
	secretPattern  = regexp.MustCompile(`(?:sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|AKIA[A-Z0-9]{16})`)
	cardPattern    = regexp.MustCompile(`\b(?:[0-9][ -]?){13,19}\b`)
)

func NewPIIRedactor(enabled bool) *PIIRedactor {
	return &PIIRedactor{
		enabled: enabled,
		values:  make(map[string]string),
		counts:  make(map[string]int),
	}
}

func (r *PIIRedactor) Redact(text string) string {
	if !r.enabled {
		return text
	}
	text = r.replace(text, emailPattern, "EMAIL")
	text = r.replace(text, panPattern, "ID")
	text = r.replace(text, aadhaarPattern, "ID")
	text = r.replace(text, secretPattern, "SECRET")
	text = r.replaceCardNumbers(text)
	return text
}

func (r *PIIRedactor) replace(text string, pattern *regexp.Regexp, kind string) string {
	return pattern.ReplaceAllStringFunc(text, func(value string) string {
		placeholder := r.placeholder(kind, value)
		return placeholder
	})
}

func (r *PIIRedactor) replaceCardNumbers(text string) string {
	return cardPattern.ReplaceAllStringFunc(text, func(value string) string {
		digits := strings.Map(func(ch rune) rune {
			if ch >= '0' && ch <= '9' {
				return ch
			}
			return -1
		}, value)
		if luhnValid(digits) {
			return r.placeholder("CARD", value)
		}
		return value
	})
}

func (r *PIIRedactor) placeholder(kind, original string) string {
	r.counts[kind]++
	placeholder := "<" + kind + "_" + itoa(r.counts[kind]) + ">"
	r.values[placeholder] = original
	return placeholder
}

func (r *PIIRedactor) Unmask(text string) string {
	for placeholder, original := range r.values {
		text = strings.ReplaceAll(text, placeholder, original)
	}
	return text
}

func (r *PIIRedactor) UnmaskStreamChunk(chunk string, final bool) string {
	r.streamPending += chunk
	for placeholder, original := range r.values {
		r.streamPending = strings.ReplaceAll(r.streamPending, placeholder, original)
	}
	if final {
		result := r.streamPending
		r.streamPending = ""
		return result
	}
	cut := len(r.streamPending)
	for i := 0; i < len(r.streamPending); i++ {
		suffix := r.streamPending[i:]
		for placeholder := range r.values {
			if len(suffix) < len(placeholder) && strings.HasPrefix(placeholder, suffix) {
				cut = i
				break
			}
		}
		if cut != len(r.streamPending) {
			break
		}
	}
	result := r.streamPending[:cut]
	r.streamPending = r.streamPending[cut:]
	return result
}

func luhnValid(digits string) bool {
	if len(digits) < 13 {
		return false
	}
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		n := int(digits[i] - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

func itoa(value int) string {
	const digits = "0123456789"
	if value == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = digits[value%10]
		value /= 10
	}
	return string(buf[i:])
}
