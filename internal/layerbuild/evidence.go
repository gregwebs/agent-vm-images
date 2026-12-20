package layerbuild

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// appendFile writes one line without buffering, so a killed run keeps every
// record written before the kill.
func appendFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func replaceFile(path, text string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// sanitize matches the shell's tr -c 'a-z0-9-' '_' pipeline after lowercasing.
func sanitize(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		character := value[index]
		if character >= 'A' && character <= 'Z' {
			character += 'a' - 'A'
		}
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '-' {
			builder.WriteByte(character)
		} else {
			builder.WriteByte('_')
		}
	}
	return builder.String()
}

func getenvDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func makeRunID(layer, platform string, pid int, now time.Time) string {
	raw := fmt.Sprintf("%s-%s-%d-%d-%s-%s",
		getenvDefault("GITHUB_RUN_ID", "local"),
		getenvDefault("GITHUB_RUN_ATTEMPT", "0"),
		pid, now.Unix(), sanitize(layer), sanitize(platform))
	if len(raw) > 100 {
		raw = raw[:100]
	}
	return raw
}

func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	safe := true
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("_@%+=:,./-", rune(character)) {
			continue
		}
		safe = false
		break
	}
	if safe {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func recordCommandLine(label string, argv []string) string {
	quoted := make([]string, 0, len(argv))
	for _, argument := range argv {
		quoted = append(quoted, shellQuote(argument))
	}
	return fmt.Sprintf("command.%s=%s \n", label, strings.Join(quoted, " "))
}

func truncateEvidence(path string) error {
	return replaceFile(path, "")
}
