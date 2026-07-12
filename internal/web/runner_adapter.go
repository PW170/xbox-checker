package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"xbox-code-tool/internal/auth"
	"xbox-code-tool/internal/redeem"
	"xbox-code-tool/internal/util"
	"xbox-code-tool/internal/xbox"
)

type LogEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type RunnerAdapter struct {
	root     string
	mu       sync.Mutex
	running  bool
	cancel   chan struct{}
	subs     map[int]chan LogEvent
	subID    int
	logLines []string
}

func NewRunnerAdapter(root string) *RunnerAdapter {
	return &RunnerAdapter{
		root:     root,
		subs:     make(map[int]chan LogEvent),
		logLines: make([]string, 0, 1000),
	}
}

func (ra *RunnerAdapter) Status() map[string]interface{} {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	lines := make([]string, len(ra.logLines))
	copy(lines, ra.logLines)
	return map[string]interface{}{
		"running":   ra.running,
		"log_lines": lines,
	}
}

func (ra *RunnerAdapter) IsRunning() bool {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.running
}

func (ra *RunnerAdapter) Subscribe() chan LogEvent {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	ch := make(chan LogEvent, 512)
	ra.subID++
	ra.subs[ra.subID] = ch
	return ch
}

func (ra *RunnerAdapter) Unsubscribe(ch chan LogEvent) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	for id, c := range ra.subs {
		if c == ch {
			delete(ra.subs, id)
			return
		}
	}
}

func (ra *RunnerAdapter) broadcast(event LogEvent) {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	data, _ := json.Marshal(event)
	line := fmt.Sprintf("[%s] %s", event.Type, string(data))
	ra.logLines = append(ra.logLines, line)
	if len(ra.logLines) > 10000 {
		ra.logLines = ra.logLines[len(ra.logLines)-5000:]
	}
	for _, ch := range ra.subs {
		select {
		case ch <- event:
		default:
		}
	}
}

func (ra *RunnerAdapter) Stop() {
	ra.mu.Lock()
	defer ra.mu.Unlock()
	if ra.cancel != nil {
		close(ra.cancel)
		ra.cancel = nil
	}
	ra.running = false
}

func (ra *RunnerAdapter) Start(threads int, minDelay, maxDelay float64, runDir string) {
	ra.mu.Lock()
	if ra.running {
		ra.mu.Unlock()
		return
	}
	ra.running = true
	ra.cancel = make(chan struct{})
	ra.mu.Unlock()

	defer func() {
		ra.mu.Lock()
		ra.running = false
		ra.mu.Unlock()
		ra.broadcast(LogEvent{Type: "done", Data: json.RawMessage(`{}`)})
	}()

	emit := func(typ, msg string) {
		data, _ := json.Marshal(map[string]string{"message": msg})
		ra.broadcast(LogEvent{Type: typ, Data: data})
	}

	emit("info", "Starting Xbox Code Tool...")
	emit("info", fmt.Sprintf("Threads: %d, Delay: %.1f-%.1fs", threads, minDelay, maxDelay))

	select {
	case <-ra.cancel:
		emit("info", "Cancelled.")
		return
	default:
	}

	accounts := readAccountLines(filepath.Join(ra.root, "acc.txt"))
	cookieFiles := readCookieFilesFrom(filepath.Join(ra.root, "cookies"))

	emit("info", fmt.Sprintf("Loaded %d accounts, %d cookie files", len(accounts), len(cookieFiles)))

	if len(accounts) == 0 && len(cookieFiles) == 0 {
		emit("error", "No accounts or cookie files found!")
		return
	}

	select {
	case <-ra.cancel:
		emit("info", "Cancelled.")
		return
	default:
	}

	codeRe := regexp.MustCompile(util.CodePattern())
	plainRe := regexp.MustCompile(`[A-Z0-9]{25}`)
	foundCodes := make(map[string]bool)

	for i, combo := range accounts {
		select {
		case <-ra.cancel:
			emit("info", "Cancelled.")
			return
		default:
		}

		parts := strings.SplitN(combo, ":", 2)
		if len(parts) != 2 {
			continue
		}
		email := parts[0]
		emit("progress", fmt.Sprintf("[%d/%d] %s...", i+1, len(accounts), email))

		client, err := auth.CreateClient()
		if err != nil {
			emit("error", fmt.Sprintf("%s: create client: %v", email, err))
			continue
		}

		urlPost, sftTag, err := auth.GetMSTokens(client)
		if err != nil {
			emit("error", fmt.Sprintf("%s: auth page: %v", email, err))
			continue
		}

		msToken, err := auth.LoginViaPost(client, email, parts[1], urlPost, sftTag)
		if err != nil {
			emit("error", fmt.Sprintf("%s: login: %v", email, err))
			continue
		}

		uhs, userToken, err := xbox.AuthenticateXBL(client, msToken)
		if err != nil {
			emit("error", fmt.Sprintf("%s: XBL: %v", email, err))
			continue
		}

		xstsToken, err := xbox.AuthenticateXSTS(client, userToken)
		if err != nil {
			emit("error", fmt.Sprintf("%s: XSTS: %v", email, err))
			continue
		}

		authHeader := fmt.Sprintf("XBL3.0 x=%s;%s", uhs, xstsToken)
		rawMsgs, err := xbox.FetchMessages(client, authHeader)
		if err != nil {
			emit("warn", fmt.Sprintf("%s: messages: %v", email, err))
			continue
		}

		for _, c := range findCodes(rawMsgs, codeRe, plainRe) {
			foundCodes[c] = true
		}
		emit("progress", fmt.Sprintf("%s: done", email))
	}

	for _, cookiePath := range cookieFiles {
		select {
		case <-ra.cancel:
			emit("info", "Cancelled.")
			return
		default:
		}

		name := filepath.Base(cookiePath)
		emit("progress", fmt.Sprintf("[COOKIE] %s...", name))

		client, err := auth.CreateClientWithCookies(cookiePath)
		if err != nil {
			emit("error", fmt.Sprintf("[COOKIE] %s: load: %v", name, err))
			continue
		}

		msToken, err := auth.LoginWithCookies(client)
		if err != nil {
			emit("error", fmt.Sprintf("[COOKIE] %s: auth: %v", name, err))
			continue
		}

		uhs, userToken, err := xbox.AuthenticateXBL(client, msToken)
		if err != nil {
			emit("error", fmt.Sprintf("[COOKIE] %s: XBL: %v", name, err))
			continue
		}

		xstsToken, err := xbox.AuthenticateXSTS(client, userToken)
		if err != nil {
			emit("error", fmt.Sprintf("[COOKIE] %s: XSTS: %v", name, err))
			continue
		}

		authHeader := fmt.Sprintf("XBL3.0 x=%s;%s", uhs, xstsToken)
		rawMsgs, err := xbox.FetchMessages(client, authHeader)
		if err != nil {
			emit("warn", fmt.Sprintf("[COOKIE] %s: messages: %v", name, err))
			continue
		}

		for _, c := range findCodes(rawMsgs, codeRe, plainRe) {
			foundCodes[c] = true
		}
		emit("progress", fmt.Sprintf("[COOKIE] %s: done", name))
	}

	emit("info", fmt.Sprintf("Phase 1 complete: %d unique codes", len(foundCodes)))

	select {
	case <-ra.cancel:
		emit("info", "Cancelled.")
		return
	default:
	}

	codeList := make([]string, 0, len(foundCodes))
	for c := range foundCodes {
		codeList = append(codeList, c)
	}

	if len(codeList) == 0 {
		emit("info", "No codes to validate.")
		return
	}

	validLines := validateCodes(codeList, accounts, threads, minDelay, maxDelay, emit, ra.cancel)

	emit("info", fmt.Sprintf("Complete! %d valid code(s).", len(validLines)))

	if len(validLines) > 0 {
		validPath := filepath.Join(runDir, "valid_codes.txt")
		f, _ := os.OpenFile(validPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if f != nil {
			for _, line := range validLines {
				f.WriteString(line + "\n")
			}
			f.Close()
		}
	}

	emit("done", fmt.Sprintf("All done. Results in %s", runDir))
}

func readAccountLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, ":") {
			out = append(out, line)
		}
	}
	return out
}

func readCookieFilesFrom(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".txt") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func findCodes(raw interface{}, codeRe, plainRe *regexp.Regexp) []string {
	var codes []string
	messages := collectText(raw)
	for _, s := range messages {
		str, ok := s.(string)
		if !ok {
			continue
		}
		for _, m := range codeRe.FindAllString(str, -1) {
			n := normalizeCode(m)
			if n != "" {
				codes = append(codes, n)
			}
		}
		for _, m := range plainRe.FindAllString(str, -1) {
			n := normalizeCode(m)
			if n != "" {
				codes = append(codes, n)
			}
		}
	}
	return codes
}

func normalizeCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, " ", "")
	return code
}

func collectText(obj interface{}) []interface{} {
	var results []interface{}
	switch v := obj.(type) {
	case map[string]interface{}:
		for key, val := range v {
			if key == "text" {
				results = append(results, val)
			} else {
				results = append(results, collectText(val)...)
			}
		}
	case []interface{}:
		for _, item := range v {
			results = append(results, collectText(item)...)
		}
	}
	return results
}

func validateCodes(codes []string, accounts []string, threads int, minDelay, maxDelay float64, emit func(string, string), cancel chan struct{}) []string {
	type workItem struct {
		code  string
		retry int
	}

	var validLines []string
	var mu sync.Mutex
	var wg sync.WaitGroup

	workCh := make(chan workItem, len(codes)+100)
	for _, c := range codes {
		workCh <- workItem{code: c, retry: 0}
	}

	numWorkers := threads
	if numWorkers > len(accounts) {
		numWorkers = len(accounts)
	}
	if numWorkers == 0 {
		emit("warn", "No accounts for validation")
		return nil
	}

	sem := make(chan struct{}, numWorkers)

	for i := 0; i < numWorkers; i++ {
		parts := strings.SplitN(accounts[i], ":", 2)
		if len(parts) != 2 {
			continue
		}
		email := parts[0]
		passwd := parts[1]

		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			client, err := auth.CreateClient()
			if err != nil {
				return
			}
			loginClient, err := auth.LoginAccount(email, passwd, client)
			if err != nil {
				return
			}
			checker := redeem.NewChecker(loginClient)

			for {
				select {
				case <-cancel:
					return
				case wi, ok := <-workCh:
					if !ok {
						return
					}

					delay := minDelay + float64(time.Now().UnixNano()%100)/100.0*(maxDelay-minDelay)
					time.Sleep(time.Duration(delay * float64(time.Second)))

					result := checker.ValidateCode(wi.code)
					emit(strings.ToLower(result.Status), fmt.Sprintf("%s: %s", wi.code, result.Message))

					if result.Status == "RATE_LIMITED" || result.Status == "ERROR" {
						if wi.retry < 2 {
							workCh <- workItem{code: wi.code, retry: wi.retry + 1}
						}
					}

					if result.Status == "VALID" || result.Status == "BALANCE_CODE" {
						mu.Lock()
						validLines = append(validLines, result.Message)
						mu.Unlock()
					}
				}
			}
		}()
	}

	wg.Wait()
	close(workCh)
	return validLines
}
