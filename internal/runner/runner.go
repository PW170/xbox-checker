package runner

import (
	"fmt"
	"math/rand"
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

type Config struct {
	Root       string
	RunDir     string
	Threads    int
	Keyword    string
	MinDelay   float64
	MaxDelay   float64
}

type codeWork struct {
	code  string
	retry int
}

type codeQueue struct {
	mu    sync.Mutex
	items []codeWork
}

func (q *codeQueue) pop() *codeWork {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	item := q.items[0]
	q.items = q.items[1:]
	return &item
}

func (q *codeQueue) push(w codeWork) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, w)
}

func (q *codeQueue) length() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func Run(cfg Config) error {
	util.EnsureInputs(cfg.Root)

	if cfg.MinDelay <= 0 {
		cfg.MinDelay = 0.3
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = 0.8
	}

	accounts := readAccounts(cfg.Root)
	cookieFiles := readCookieFiles(cfg.Root)
	codes := collectCodesToCheck(cfg.Root, cfg.RunDir)
	proxies := readProxies(cfg.Root)

	util.PrintColored(
		fmt.Sprintf("Loaded %d accounts, %d cookie files, %d codes, %d proxies", len(accounts), len(cookieFiles), len(codes), len(proxies)),
		util.Cyan,
	)

	if len(accounts) == 0 && len(cookieFiles) == 0 {
		util.PrintColored("No accounts or cookie files found. Add entries to acc.txt or place cookie files in cookies/", util.Red)
		return nil
	}

	fw := util.NewSafeFileWriter()
	codePattern := regexp.MustCompile(util.CodePattern())
	plainPattern := regexp.MustCompile(`[A-Z0-9]{25}`)

	util.PrintColored("[Phase 1] Fetching messages and extracting codes...", util.Magenta)

	discoveredCodesPath := filepath.Join(cfg.RunDir, "codes.txt")
	msgsPath := filepath.Join(cfg.RunDir, "msgs.txt")
	errorsPath := filepath.Join(cfg.RunDir, "errors.txt")

	var wg sync.WaitGroup
	sem := make(chan struct{}, cfg.Threads)

	for _, account := range accounts {
		if !strings.Contains(account, ":") {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(combo string) {
			defer wg.Done()
			defer func() { <-sem }()
			processAccount(combo, codePattern, plainPattern, cfg.Keyword, discoveredCodesPath, msgsPath, errorsPath, fw)
		}(account)
	}

	for _, cookiePath := range cookieFiles {
		wg.Add(1)
		sem <- struct{}{}
		go func(cPath string) {
			defer wg.Done()
			defer func() { <-sem }()
			processCookieAccount(cPath, codePattern, plainPattern, cfg.Keyword, discoveredCodesPath, msgsPath, errorsPath, fw)
		}(cookiePath)
	}
	wg.Wait()

	util.PrintColored("[Phase 2] Checking discovered codes...", util.Magenta)

	codes = collectCodesToCheck(cfg.Root, cfg.RunDir)
	if len(codes) == 0 {
		util.PrintColored("No codes available for validation.", util.Yellow)
		return nil
	}

	resultFiles := map[string]string{
		"VALID":        filepath.Join(cfg.RunDir, "valid_codes.txt"),
		"BALANCE_CODE": filepath.Join(cfg.RunDir, "valid_codes.txt"),
	}

	codeQueue := &codeQueue{}
	for _, c := range codes {
		codeQueue.push(codeWork{code: c, retry: 0})
	}

	numWorkers := cfg.Threads
	if numWorkers > len(accounts) {
		numWorkers = len(accounts)
	}

	var wg2 sync.WaitGroup
	sem2 := make(chan struct{}, numWorkers)

	for i := 0; i < numWorkers; i++ {
		combo := accounts[i]

		wg2.Add(1)
		sem2 <- struct{}{}
		go func(account string) {
			defer wg2.Done()
			defer func() { <-sem2 }()

			parts := strings.SplitN(account, ":", 2)
			if len(parts) != 2 {
				return
			}
			email := parts[0]
			passwd := parts[1]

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
				work := codeQueue.pop()
				if work == nil {
					return
				}

				alive := processCodeWork(checker, work, resultFiles, cfg.MinDelay, cfg.MaxDelay, fw, codeQueue)
				if !alive {
					return
				}
			}
		}(combo)
	}
	wg2.Wait()

	remaining := codeQueue.length()
	if remaining > 0 {
		util.PrintColored(fmt.Sprintf("Warning: %d code(s) remain unchecked (insufficient valid accounts).", remaining), util.Yellow)
	}

	util.PrintColored(fmt.Sprintf("Finished. Check %s for run-specific outputs.", cfg.RunDir), util.Green)
	return nil
}

func processAccount(combo string, codePattern, plainPattern *regexp.Regexp, keyword, codesPath, msgsPath, errorsPath string, fw *util.SafeFileWriter) {
	combo = strings.TrimSpace(combo)
	parts := strings.SplitN(combo, ":", 2)
	if len(parts) != 2 {
		return
	}
	email := parts[0]
	passwd := parts[1]

	client, err := auth.CreateClient()
	if err != nil {
		util.PrintColored(fmt.Sprintf("[ERROR] %s: %v", email, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	urlPost, sftTag, err := auth.GetMSTokens(client)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[LOGIN] %s could not reach initial Microsoft auth page", email), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	msToken, err := auth.LoginViaPost(client, email, passwd, urlPost, sftTag)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[LOGIN] %s did not receive an access token", email), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	uhs, userToken, err := xbox.AuthenticateXBL(client, msToken)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[XBL] %s auth failed: %v", email, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	xstsToken, err := xbox.AuthenticateXSTS(client, userToken)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[XSTS] %s failed: %v", email, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	authHeader := fmt.Sprintf("XBL3.0 x=%s;%s", uhs, xstsToken)
	rawMsgs, err := xbox.FetchMessages(client, authHeader)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[MSG] %s returned error: %v", email, err), util.Yellow)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", email, err))
		return
	}

	messages := findAllMessages(rawMsgs)
	var foundCodes []string
	var foundMessages []string

	for _, msg := range messages {
		s, ok := msg.(string)
		if !ok {
			continue
		}
		if strings.Contains(strings.ToLower(s), strings.ToLower(keyword)) {
			foundMessages = append(foundMessages, s)
		}
		matches := codePattern.FindAllString(s, -1)
		for _, m := range matches {
			foundCodes = append(foundCodes, m)
		}
		if len(matches) == 0 {
			plainMatches := plainPattern.FindAllString(s, -1)
			for _, m := range plainMatches {
				foundCodes = append(foundCodes, util.NormalizeCode(m))
			}
		}
	}

	if len(foundCodes) > 0 {
		util.PrintColored(fmt.Sprintf("[FOUND] %s: %d code(s)", email, len(foundCodes)), util.Green)
		for _, code := range foundCodes {
			fw.Write(codesPath, code)
		}
	} else if len(foundMessages) > 0 {
		util.PrintColored(fmt.Sprintf("[MSG] %s: matched messages but no code pattern found", email), util.Yellow)
	} else {
		util.PrintColored(fmt.Sprintf("[NONE] %s: no matching messages", email), util.Cyan)
	}

	if len(foundMessages) > 0 {
		limit := 10
		if len(foundMessages) < limit {
			limit = len(foundMessages)
		}
		content := fmt.Sprintf("[%s]\n%s", email, strings.Join(foundMessages[:limit], "\n"))
		fw.Write(msgsPath, content)
	}
}

func processCodeWork(checker *redeem.Checker, work *codeWork, resultFiles map[string]string, minDelay, maxDelay float64, fw *util.SafeFileWriter, queue *codeQueue) bool {
	code := work.code

	delay := minDelay + rand.Float64()*(maxDelay-minDelay)
	time.Sleep(time.Duration(delay * float64(time.Second)))

	result := checker.ValidateCode(code)
	status := result.Status
	message := result.Message

	switch status {
	case "VALID":
		util.PrintColored(fmt.Sprintf("[VALID] %s | %s | redeemed=false", code, result.ProductTitle), util.Green)
	case "BALANCE_CODE":
		util.PrintColored(fmt.Sprintf("[BALANCE] %s | redeemed=false", message), util.Green)
	case "REDEEMED":
		util.PrintColored(fmt.Sprintf("[REDEEMED] %s | redeemed=yes", code), util.Red)
	case "EXPIRED":
		util.PrintColored(fmt.Sprintf("[EXPIRED] %s | redeemed=no", code), util.Yellow)
	case "REGION_LOCKED":
		util.PrintColored(fmt.Sprintf("[REGION] %s | redeemed=no", code), util.Magenta)
	case "INVALID":
		util.PrintColored(fmt.Sprintf("[INVALID] %s | redeemed=no", code), util.Yellow)
	case "RATE_LIMITED":
		util.PrintColored(fmt.Sprintf("[RATE LIMIT] %s (retry %d) | redeemed=unknown", code, work.retry), util.Yellow)
		if work.retry < 2 {
			queue.push(codeWork{code: code, retry: work.retry + 1})
			return true
		}
	case "ERROR":
		util.PrintColored(fmt.Sprintf("[ERROR] %s (retry %d) | %s", code, work.retry, message), util.Red)
		if work.retry < 2 {
			queue.push(codeWork{code: code, retry: work.retry + 1})
			return true
		}
	default:
		util.PrintColored(fmt.Sprintf("[ERROR] %s | %s", code, message), util.Red)
	}

	if filePath, ok := resultFiles[status]; ok && message != "" {
		fw.Write(filePath, message)
	}
	return true
}

func findAllMessages(obj interface{}) []interface{} {
	var results []interface{}
	switch v := obj.(type) {
	case map[string]interface{}:
		for key, val := range v {
			if key == "text" {
				results = append(results, val)
			} else {
				results = append(results, findAllMessages(val)...)
			}
		}
	case []interface{}:
		for _, item := range v {
			results = append(results, findAllMessages(item)...)
		}
	}
	return results
}

func readAccounts(root string) []string {
	lines := util.ReadLines(filepath.Join(root, "acc.txt"))
	var accounts []string
	for _, line := range lines {
		if strings.Contains(line, ":") {
			accounts = append(accounts, line)
		}
	}
	return accounts
}

func processCookieAccount(cookiePath string, codePattern, plainPattern *regexp.Regexp, keyword, codesPath, msgsPath, errorsPath string, fw *util.SafeFileWriter) {
	fileName := filepath.Base(cookiePath)
	util.Debug(fmt.Sprintf("[COOKIE] Processing %s", fileName))

	client, err := auth.CreateClientWithCookies(cookiePath)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[COOKIE] %s: failed to load cookies: %v", fileName, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", fileName, err))
		return
	}

	msToken, err := auth.LoginWithCookies(client)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[COOKIE] %s: failed to get access token: %v", fileName, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", fileName, err))
		return
	}

	uhs, userToken, err := xbox.AuthenticateXBL(client, msToken)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[COOKIE] %s: XBL auth failed: %v", fileName, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", fileName, err))
		return
	}

	xstsToken, err := xbox.AuthenticateXSTS(client, userToken)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[COOKIE] %s: XSTS failed: %v", fileName, err), util.Red)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", fileName, err))
		return
	}

	authHeader := fmt.Sprintf("XBL3.0 x=%s;%s", uhs, xstsToken)
	rawMsgs, err := xbox.FetchMessages(client, authHeader)
	if err != nil {
		util.PrintColored(fmt.Sprintf("[COOKIE] %s: message fetch failed: %v", fileName, err), util.Yellow)
		fw.Write(errorsPath, fmt.Sprintf("%s: %v", fileName, err))
		return
	}

	messages := findAllMessages(rawMsgs)
	var foundCodes []string
	var foundMessages []string

	for _, msg := range messages {
		s, ok := msg.(string)
		if !ok {
			continue
		}
		if strings.Contains(strings.ToLower(s), strings.ToLower(keyword)) {
			foundMessages = append(foundMessages, s)
		}
		matches := codePattern.FindAllString(s, -1)
		for _, m := range matches {
			foundCodes = append(foundCodes, m)
		}
		if len(matches) == 0 {
			plainMatches := plainPattern.FindAllString(s, -1)
			for _, m := range plainMatches {
				foundCodes = append(foundCodes, util.NormalizeCode(m))
			}
		}
	}

	label := "[COOKIE] " + fileName
	if len(foundCodes) > 0 {
		util.PrintColored(fmt.Sprintf("%s: %d code(s)", label, len(foundCodes)), util.Green)
		for _, code := range foundCodes {
			fw.Write(codesPath, code)
		}
	} else if len(foundMessages) > 0 {
		util.PrintColored(fmt.Sprintf("%s: matched messages but no code pattern found", label), util.Yellow)
	} else {
		util.PrintColored(fmt.Sprintf("%s: no matching messages", label), util.Cyan)
	}

	if len(foundMessages) > 0 {
		limit := 10
		if len(foundMessages) < limit {
			limit = len(foundMessages)
		}
		content := fmt.Sprintf("[%s]\n%s", fileName, strings.Join(foundMessages[:limit], "\n"))
		fw.Write(msgsPath, content)
	}
}

func readCookieFiles(root string) []string {
	cookiesListPath := filepath.Join(root, "cookies.txt")
	if paths := util.ReadLines(cookiesListPath); len(paths) > 0 {
		return paths
	}

	cookiesDir := filepath.Join(root, "cookies")
	if info, err := os.Stat(cookiesDir); err == nil && info.IsDir() {
		entries, _ := os.ReadDir(cookiesDir)
		var files []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".txt") {
				files = append(files, filepath.Join(cookiesDir, e.Name()))
			}
		}
		return files
	}

	return nil
}

func readProxies(root string) []string {
	return util.ReadLines(filepath.Join(root, "proxies.txt"))
}

func collectCodesToCheck(root, runDir string) []string {
	seen := make(map[string]bool)
	var codes []string

	codePattern := regexp.MustCompile(util.CodePattern())
	plainPattern := regexp.MustCompile(`[A-Z0-9]{25}`)

	for _, line := range util.ReadLines(filepath.Join(root, "codes.txt")) {
		for _, m := range codePattern.FindAllString(line, -1) {
			n := util.NormalizeCode(m)
			if n != "" && !seen[n] {
				seen[n] = true
				codes = append(codes, n)
			}
		}
		for _, m := range plainPattern.FindAllString(line, -1) {
			n := util.NormalizeCode(m)
			if n != "" && !seen[n] {
				seen[n] = true
				codes = append(codes, n)
			}
		}
	}

	discoveredPath := filepath.Join(runDir, "codes.txt")
	if _, err := os.Stat(discoveredPath); err == nil {
		for _, line := range util.ReadLines(discoveredPath) {
			for _, m := range codePattern.FindAllString(line, -1) {
				n := util.NormalizeCode(m)
				if n != "" && !seen[n] {
					seen[n] = true
					codes = append(codes, n)
				}
			}
			for _, m := range plainPattern.FindAllString(line, -1) {
				n := util.NormalizeCode(m)
				if n != "" && !seen[n] {
					seen[n] = true
					codes = append(codes, n)
				}
			}
		}
	}

	return codes
}