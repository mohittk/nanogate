package main

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

func terminalColor(text, style string) string {
	if _, disabled := os.LookupEnv("NO_COLOR"); disabled ||
		os.Getenv("TERM") == "dumb" ||
		!term.IsTerminal(int(os.Stdout.Fd())) {
		return text
	}
	return "\x1b[" + style + "m" + text + "\x1b[0m"
}

func cliLabel(text string) string {
	return terminalColor(text, "1;36")
}

func cliHeader(text string) string {
	return terminalColor(text, "1;33")
}

func cliSuccess(text string) string {
	return terminalColor(text, "1;32")
}

func cliInstruction(text string) string {
	return terminalColor(text, "1;33")
}

func cliWarning(text string) string {
	return terminalColor(text, "1;31")
}

func cliStatus(status string) string {
	switch strings.ToLower(status) {
	case "active":
		return terminalColor(status, "32")
	case "ended":
		return terminalColor(status, "2")
	default:
		return terminalColor(status, "33")
	}
}

func cliHTTPStatus(status int) string {
	style := "31"
	if status >= 200 && status < 300 {
		style = "32"
	} else if status < 500 {
		style = "33"
	}
	return terminalColor(fmt.Sprint(status), style)
}
