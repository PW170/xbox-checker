package util

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var PrintMu sync.Mutex

const (
	Reset   = "\033[0m"
	Red     = "\033[31m"
	Green   = "\033[32m"
	Yellow  = "\033[33m"
	Blue    = "\033[34m"
	Magenta = "\033[35m"
	Cyan    = "\033[36m"
	White   = "\033[37m"
)

func PrintColored(msg string, color string) {
	PrintMu.Lock()
	defer PrintMu.Unlock()
	fmt.Printf("%s%s%s\n", color, msg, Reset)
}

func CreateRunDir(resultsDir string) (string, error) {
	if err := os.MkdirAll(resultsDir, 0755); err != nil {
		return "", err
	}
	ts := time.Now().Format("20060102_150405")
	runDir := filepath.Join(resultsDir, fmt.Sprintf("run_%s", ts))
	if err := os.MkdirAll(runDir, 0755); err != nil {
		return "", err
	}
	return runDir, nil
}

type SafeFileWriter struct {
	mu sync.Mutex
}

func NewSafeFileWriter() *SafeFileWriter {
	return &SafeFileWriter{}
}

func (w *SafeFileWriter) Write(filePath, content string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(content + "\n")
}

func CodePattern() string {
	return `[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5}`
}

func NormalizeCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, " ", "")
	code = strings.TrimSuffix(code, "-")
	if len(code) == 25 && !strings.Contains(code, "-") && isAlphaNum(code) {
		var parts []string
		for i := 0; i < 25; i += 5 {
			parts = append(parts, code[i:i+5])
		}
		return strings.Join(parts, "-")
	}
	if len(code) >= 5 {
		return code
	}
	return code
}

func isAlphaNum(s string) bool {
	for _, c := range s {
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func ReadLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func EnsureInputs(root string) {
	accPath := filepath.Join(root, "acc.txt")
	codesPath := filepath.Join(root, "codes.txt")
	proxiesPath := filepath.Join(root, "proxies.txt")
	cookiesListPath := filepath.Join(root, "cookies.txt")
	cookiesDir := filepath.Join(root, "cookies")

	if _, err := os.Stat(accPath); os.IsNotExist(err) {
		os.WriteFile(accPath, []byte("example@example.com:password123\n"), 0644)
	}
	if _, err := os.Stat(codesPath); os.IsNotExist(err) {
		os.WriteFile(codesPath, []byte("XXXXX-XXXXX-XXXXX-XXXXX-XXXXX\n"), 0644)
	}
	if _, err := os.Stat(proxiesPath); os.IsNotExist(err) {
		os.WriteFile(proxiesPath, []byte{}, 0644)
	}
	if _, err := os.Stat(cookiesListPath); os.IsNotExist(err) {
		os.WriteFile(cookiesListPath, []byte{}, 0644)
	}
	if _, err := os.Stat(cookiesDir); os.IsNotExist(err) {
		os.MkdirAll(cookiesDir, 0755)
	}
}

func Debug(msg string) {
	if os.Getenv("XBOX_DEBUG") == "1" {
		PrintMu.Lock()
		defer PrintMu.Unlock()
		fmt.Printf("%s[DEBUG] %s%s\n", Magenta, msg, Reset)
	}
}