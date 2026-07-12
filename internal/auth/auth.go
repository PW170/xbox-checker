package auth

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
	"xbox-code-tool/internal/util"
)

func newRetryablePostReq(url, contentType string, form url.Values) *http.Request {
	encoded := form.Encode()
	body := bytes.NewReader([]byte(encoded))
	req, err := http.NewRequest("POST", url, body)
	if err != nil {
		req, _ = http.NewRequest("POST", url, nil)
		return req
	}
	req.Header.Set("Content-Type", contentType)
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte(encoded))), nil
	}
	req.ContentLength = int64(len(encoded))
	return req
}

const authURL = "https://login.live.com/oauth20_authorize.srf?client_id=00000000402B5328&redirect_uri=https://login.live.com/oauth20_desktop.srf&scope=service::user.auth.xboxlive.com::MBI_SSL&display=touch&response_type=token&locale=en"

func CreateTransport() *http.Transport {
	return &http.Transport{
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
		MaxIdleConns:          20,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		DisableCompression:    false,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}
}

type retryRoundTripper struct {
	base     http.RoundTripper
	maxRetry int
}

func (r *retryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	for i := 0; i < r.maxRetry; i++ {
		shouldRetry := false
		switch resp.StatusCode {
		case 429, 500, 502, 503, 504:
			shouldRetry = true
		}
		if !shouldRetry {
			return resp, nil
		}

		resp.Body.Close()
		time.Sleep(time.Duration(300*(i+1)) * time.Millisecond)

		newReq := req.Clone(req.Context())
		if req.GetBody != nil {
			body, _ := req.GetBody()
			newReq.Body = body
		} else {
			newReq.Body = nil
		}
		resp, err = r.base.RoundTrip(newReq)
		if err != nil {
			return nil, err
		}
	}
	return resp, nil
}

func CreateClient() (*http.Client, error) {
	jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return nil, err
	}
	transport := CreateTransport()
	client := &http.Client{
		Transport: &retryRoundTripper{base: transport, maxRetry: 2},
		Jar:       jar,
		Timeout:   60 * time.Second,
	}
	return client, nil
}

func GetMSTokens(client *http.Client) (urlPost, sftTag string, err error) {
	util.Debug("GetMSTokens: fetching auth page...")
	req, err := http.NewRequest("GET", authURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		util.Debug(fmt.Sprintf("GetMSTokens: request failed: %v", err))
		return "", "", err
	}
	defer resp.Body.Close()

	util.Debug(fmt.Sprintf("GetMSTokens: status %d, final URL: %s", resp.StatusCode, resp.Request.URL.String()))

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", err
	}
	text := string(body)

	sftRe := regexp.MustCompile(`value=\\"(.+?)\\"`)
	if m := sftRe.FindStringSubmatch(text); m != nil {
		sftTag = m[1]
		util.Debug(fmt.Sprintf("GetMSTokens: sft found (escaped), len=%d", len(sftTag)))
	} else {
		sftRe2 := regexp.MustCompile(`value="(.+?)"`)
		if m := sftRe2.FindStringSubmatch(text); m != nil {
			sftTag = m[1]
			util.Debug(fmt.Sprintf("GetMSTokens: sft found (unescaped), len=%d", len(sftTag)))
		}
	}
	if sftTag == "" {
		util.Debug("GetMSTokens: sft NOT found in response")
	}

	postReEsc := regexp.MustCompile(`\\"urlPost\\":\\"(.+?)\\"`)
	if m := postReEsc.FindStringSubmatch(text); m != nil {
		urlPost = m[1]
		util.Debug(fmt.Sprintf("GetMSTokens: urlPost found (escaped)"))
	}
	if urlPost == "" {
		postRe := regexp.MustCompile(`"urlPost":"(.+?)"`)
		if m := postRe.FindStringSubmatch(text); m != nil {
			urlPost = m[1]
			util.Debug(fmt.Sprintf("GetMSTokens: urlPost found (unescaped)"))
		}
	}
	if urlPost == "" {
		postRe2 := regexp.MustCompile(`urlPost:'(.+?)'`)
		if m := postRe2.FindStringSubmatch(text); m != nil {
			urlPost = m[1]
			util.Debug(fmt.Sprintf("GetMSTokens: urlPost found (single-quote)"))
		}
	}

	if urlPost == "" {
		util.Debug("GetMSTokens: urlPost NOT found in response")
		return "", "", fmt.Errorf("could not find urlPost")
	}
	return urlPost, sftTag, nil
}

func LoginAccount(email, passwd string, client *http.Client) (*http.Client, error) {
	if client == nil {
		var err error
		client, err = CreateClient()
		if err != nil {
			return nil, err
		}
	}

	urlPost, sftTag, err := GetMSTokens(client)
	if err != nil {
		return nil, err
	}

	token, err := LoginViaPost(client, email, passwd, urlPost, sftTag)
	if err != nil {
		return nil, err
	}
	_ = token
	return client, nil
}

func LoginViaPost(client *http.Client, email, passwd, urlPost, sftTag string) (string, error) {
	util.Debug(fmt.Sprintf("LoginViaPost: logging in %s", email))
	form := url.Values{}
	form.Set("login", email)
	form.Set("loginfmt", email)
	form.Set("passwd", passwd)
	form.Set("PPFT", sftTag)

	// Use a CheckRedirect that captures the access_token from URL fragment
	// (Go's HTTP client strips fragments when following redirects, so we
	//  capture it before the redirect is followed)
	var capturedToken string
	origCheckRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		if req.URL.Fragment != "" {
			if vals, _ := url.ParseQuery(req.URL.Fragment); vals.Get("access_token") != "" {
				capturedToken = vals.Get("access_token")
			}
		}
		return nil
	}
	defer func() { client.CheckRedirect = origCheckRedirect }()

	req := newRetryablePostReq(urlPost, "application/x-www-form-urlencoded", form)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		util.Debug(fmt.Sprintf("LoginViaPost: request failed: %v", err))
		return "", err
	}
	defer resp.Body.Close()

	util.Debug(fmt.Sprintf("LoginViaPost: status %d, final URL: %s", resp.StatusCode, resp.Request.URL.String()))

	msToken := ""
	if capturedToken != "" {
		msToken = capturedToken
		util.Debug(fmt.Sprintf("LoginViaPost: token captured via CheckRedirect, len=%d", len(msToken)))
	} else {
		finalURL := resp.Request.URL.String()
		if strings.Contains(finalURL, "#") {
			frag := resp.Request.URL.Fragment
			if frag != "" {
				vals, _ := url.ParseQuery(frag)
				msToken = vals.Get("access_token")
			}
		}
	}

	if msToken == "" {
		util.Debug("LoginViaPost: no token in URL fragment, checking body for bypass...")
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		text := string(body)
		if strings.Contains(text, `cancel?mkt=`) {
			util.Debug("LoginViaPost: found cancel?mkt= in body, attempting bypass flow...")
			msToken = handleBypass(client, text)
			if msToken != "" {
				util.Debug("LoginViaPost: bypass flow succeeded")
			} else {
				util.Debug("LoginViaPost: bypass flow returned empty token")
			}
		} else {
			util.Debug("LoginViaPost: no cancel bypass indicator in body")
		}
	}

	if msToken == "" {
		return "", fmt.Errorf("no access token obtained")
	}
	return msToken, nil
}

func handleBypass(client *http.Client, bodyText string) string {
	util.Debug("handleBypass: attempting bypass flow")
	iptReEsc := regexp.MustCompile(`\\"ipt\\" value=\\"(.+?)\\"`)
	iptRe := regexp.MustCompile(`"ipt" value="([^"\\]+)"`)
	ppridReEsc := regexp.MustCompile(`\\"pprid\\" value=\\"(.+?)\\"`)
	ppridRe := regexp.MustCompile(`"pprid" value="([^"\\]+)"`)
	uaidReEsc := regexp.MustCompile(`\\"uaid\\" value=\\"(.+?)\\"`)
	uaidRe := regexp.MustCompile(`"uaid" value="([^"\\]+)"`)
	postURLReEsc := regexp.MustCompile(`id=\\"fmHF\\" action=\\"(.+?)\\"`)
	postURLRe := regexp.MustCompile(`id="fmHF" action="([^"]+)"`)
	redirectReEsc := regexp.MustCompile(`\\"recoveryCancel\\":{\\"returnUrl\\":\\"(.+?)\\"`)
	redirectRe := regexp.MustCompile(`"recoveryCancel":{"returnUrl":"([^"]+)"`)

	findMatch := func(text string, escRe, plainRe *regexp.Regexp) string {
		if m := escRe.FindStringSubmatch(text); len(m) > 1 {
			return m[1]
		}
		if m := plainRe.FindStringSubmatch(text); len(m) > 1 {
			return m[1]
		}
		return ""
	}

	iptM := findMatch(bodyText, iptReEsc, iptRe)
	ppridM := findMatch(bodyText, ppridReEsc, ppridRe)
	uaidM := findMatch(bodyText, uaidReEsc, uaidRe)
	postURLM := findMatch(bodyText, postURLReEsc, postURLRe)

	util.Debug(fmt.Sprintf("handleBypass: ipt=%s pprid=%s uaid=%s postURL=%s",
		ellipsis(iptM, 20), ellipsis(ppridM, 20), ellipsis(uaidM, 20), ellipsis(postURLM, 60)))

	if iptM == "" || ppridM == "" || uaidM == "" || postURLM == "" {
		util.Debug("handleBypass: missing required fields, aborting")
		return ""
	}

	form := url.Values{}
	form.Set("ipt", iptM)
	form.Set("pprid", ppridM)
	form.Set("uaid", uaidM)

	util.Debug(fmt.Sprintf("handleBypass: posting bypass form to %s", ellipsis(postURLM, 60)))
	req := newRetryablePostReq(postURLM, "application/x-www-form-urlencoded", form)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		util.Debug(fmt.Sprintf("handleBypass: bypass post failed: %v", err))
		return ""
	}
	defer resp.Body.Close()

	retBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return ""
	}

	retText := string(retBody)
	finalRedirect := findMatch(retText, redirectReEsc, redirectRe)
	util.Debug(fmt.Sprintf("handleBypass: final redirect=%s", ellipsis(finalRedirect, 80)))

	if finalRedirect == "" {
		util.Debug("handleBypass: no redirect URL found")
		return ""
	}

	util.Debug("handleBypass: following redirect to get access token...")
	req2, err := http.NewRequest("GET", finalRedirect, nil)
	if err != nil {
		return ""
	}
	req2.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp2, err := client.Do(req2)
	if err != nil {
		util.Debug(fmt.Sprintf("handleBypass: redirect GET failed: %v", err))
		return ""
	}
	defer resp2.Body.Close()

	frag := resp2.Request.URL.Fragment
	util.Debug(fmt.Sprintf("handleBypass: final URL has fragment: %v", frag != ""))
	if frag != "" {
		vals, _ := url.ParseQuery(frag)
		tok := vals.Get("access_token")
		if tok != "" {
			util.Debug(fmt.Sprintf("handleBypass: token obtained, len=%d", len(tok)))
		}
		return tok
	}
	util.Debug("handleBypass: no fragment in final URL")
	return ""
}

func ellipsis(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}