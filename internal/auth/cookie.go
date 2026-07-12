package auth

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"xbox-code-tool/internal/util"
)

func ParseNetscapeCookieFile(filePath string) ([]*http.Cookie, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open cookie file: %w", err)
	}
	defer f.Close()

	var cookies []*http.Cookie
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 7 {
			continue
		}
		domain := fields[0]
		path := fields[2]
		secure := fields[3] == "TRUE"
		expires, _ := strconv.ParseInt(fields[4], 10, 64)
		name := fields[5]
		value := fields[6]

		cookie := &http.Cookie{
			Name:     name,
			Value:    value,
			Domain:   domain,
			Path:     path,
			Secure:   secure,
			HttpOnly: false,
			Expires:  time.Unix(expires, 0),
		}
		cookies = append(cookies, cookie)
	}
	return cookies, scanner.Err()
}

func CreateClientWithCookies(cookiePath string) (*http.Client, error) {
	client, err := CreateClient()
	if err != nil {
		return nil, err
	}

	cookies, err := ParseNetscapeCookieFile(cookiePath)
	if err != nil {
		return nil, err
	}

	util.Debug(fmt.Sprintf("Loaded %d cookies from %s", len(cookies), cookiePath))

	loginLiveURL, _ := url.Parse("https://login.live.com")
	accountLiveURL, _ := url.Parse("https://account.live.com")
	accountMSURL, _ := url.Parse("https://account.microsoft.com")
	loginMSURL, _ := url.Parse("https://login.microsoftonline.com")

	for _, c := range cookies {
		client.Jar.SetCookies(loginLiveURL, []*http.Cookie{c})
		client.Jar.SetCookies(accountLiveURL, []*http.Cookie{c})
		client.Jar.SetCookies(accountMSURL, []*http.Cookie{c})
		client.Jar.SetCookies(loginMSURL, []*http.Cookie{c})
	}

	return client, nil
}

func LoginWithCookies(client *http.Client) (string, error) {
	util.Debug("LoginWithCookies: fetching OAuth authorize page...")
	var capturedToken string
	origCheckRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		if req.URL.Fragment != "" {
			if vals, _ := url.ParseQuery(req.URL.Fragment); vals.Get("access_token") != "" {
				capturedToken = vals.Get("access_token")
				util.Debug("LoginWithCookies: token captured via CheckRedirect")
			}
		}
		return nil
	}
	defer func() { client.CheckRedirect = origCheckRedirect }()

	req, err := http.NewRequest("GET", authURL, nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		util.Debug(fmt.Sprintf("LoginWithCookies: GET failed: %v", err))
		return "", err
	}
	defer resp.Body.Close()

	if capturedToken != "" {
		util.Debug("LoginWithCookies: got token via direct redirect (cookies valid)")
		return capturedToken, nil
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	text := string(body)

	util.Debug(fmt.Sprintf("LoginWithCookies: status %d, final URL: %s, checking for urlPost...",
		resp.StatusCode, resp.Request.URL.String()))

	urlPost, sftTag, err := extractUrlPostAndSft(text)
	if err != nil {
		return "", fmt.Errorf("cookie auth: %w", err)
	}

	util.Debug("LoginWithCookies: urlPost found, submitting with cookies...")
	form := url.Values{}
	form.Set("PPFT", sftTag)
	if strings.Contains(text, "loginfmt") {
		form.Set("login", "")
		form.Set("loginfmt", "")
	}

	capturedToken = ""
	req2 := newRetryablePostReq(urlPost, "application/x-www-form-urlencoded", form)
	req2.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp2, err := client.Do(req2)
	if err != nil {
		return "", err
	}
	defer resp2.Body.Close()

	if capturedToken != "" {
		return capturedToken, nil
	}

	body2, _ := io.ReadAll(io.LimitReader(resp2.Body, 2<<20))
	text2 := string(body2)

	if strings.Contains(text2, `cancel?mkt=`) {
		util.Debug("LoginWithCookies: found cancel?mkt= in response, attempting bypass...")
		tok := handleBypass(client, text2)
		if tok != "" {
			return tok, nil
		}
	}

	return "", fmt.Errorf("could not obtain access token via cookies")
}

var (
	sftRe      = regexp.MustCompile(`value=\\"(.+?)\\"`)
	sftRe2     = regexp.MustCompile(`value="(.+?)"`)
	postReEsc  = regexp.MustCompile(`\\"urlPost\\":\\"(.+?)\\"`)
	postRe     = regexp.MustCompile(`"urlPost":"(.+?)"`)
	postRe2    = regexp.MustCompile(`urlPost:'(.+?)'`)
)

func extractUrlPostAndSft(text string) (urlPost, sftTag string, err error) {
	if m := sftRe.FindStringSubmatch(text); m != nil {
		sftTag = m[1]
	} else if m := sftRe2.FindStringSubmatch(text); m != nil {
		sftTag = m[1]
	}

	if m := postReEsc.FindStringSubmatch(text); m != nil {
		urlPost = m[1]
	}
	if urlPost == "" {
		if m := postRe.FindStringSubmatch(text); m != nil {
			urlPost = m[1]
		}
	}
	if urlPost == "" {
		if m := postRe2.FindStringSubmatch(text); m != nil {
			urlPost = m[1]
		}
	}

	if urlPost == "" {
		return "", "", fmt.Errorf("could not find urlPost in response")
	}
	return urlPost, sftTag, nil
}
