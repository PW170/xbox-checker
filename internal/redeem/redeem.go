package redeem

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	tokenAcquireURL = "https://account.microsoft.com/auth/acquire-onbehalf-of-token"
	storeCartURL    = "https://www.microsoft.com/store/purchase/buynowui/redeemnow"
	redeemURL       = "https://buynow.production.store-web.dynamics.com/v1.0/Redeem/PrepareRedeem/?appId=RedeemNow&context=LookupToken"
	buynowInitURL   = "https://buynowui.production.store-web.dynamics.com/akam/13/79883e11"
)

type CodeResult struct {
	Status       string
	Message      string
	ProductTitle string
	Redeemed     bool
}

type StoreCartState struct {
	MsCV            string `json:"ms_cv"`
	CorrelationID   string `json:"correlation_id"`
	TrackingID      string `json:"tracking_id"`
	VectorID        string `json:"vector_id"`
	AlternativeMuid string `json:"alternative_muid"`
}

type Checker struct {
	client     *http.Client
	mu         sync.Mutex
	token      string
	storeState *StoreCartState
}

func NewChecker(client *http.Client) *Checker {
	return &Checker{client: client}
}

func (c *Checker) GetAuthToken() (string, error) {
	c.mu.Lock()
	if c.token != "" {
		c.mu.Unlock()
		return c.token, nil
	}
	c.mu.Unlock()

	req, err := http.NewRequest("GET", buynowInitURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()

	req2, err := http.NewRequest("GET", tokenAcquireURL+"?scopes=MSComServiceMBISSL", nil)
	if err != nil {
		return "", err
	}
	req2.Header.Set("Accept", "application/json")
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Requested-With", "XMLHttpRequest")
	req2.Header.Set("Referer", "https://account.microsoft.com/billing/redeem")
	req2.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp2, err := c.client.Do(req2)
	if err != nil {
		return "", err
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != 200 {
		return "", fmt.Errorf("token acquire returned status %d (final URL: %s)", resp2.StatusCode, resp2.Request.URL.String())
	}

	body, _ := io.ReadAll(io.LimitReader(resp2.Body, 1<<20))
	var raw interface{}
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", fmt.Errorf("JSON decode failed: %w (body preview: %s)", err, string(body[:min(len(body), 200)]))
	}

	token := ""
	switch v := raw.(type) {
	case []interface{}:
		if len(v) > 0 {
			if m, ok := v[0].(map[string]interface{}); ok {
				if t, ok := m["token"].(string); ok {
					token = t
				}
			}
		}
	case map[string]interface{}:
		if t, ok := v["token"].(string); ok {
			token = t
		}
	}
	if token == "" {
		return "", fmt.Errorf("no token field in JSON response")
	}

	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return token, nil
}

func (c *Checker) GetStoreCartState() (*StoreCartState, error) {
	c.mu.Lock()
	if c.storeState != nil {
		c.mu.Unlock()
		return c.storeState, nil
	}
	c.mu.Unlock()

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(500*(attempt+1)) * time.Millisecond)
		}

		token, err := c.GetAuthToken()
		if err != nil {
			lastErr = fmt.Errorf("token acquire: %w", err)
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			continue
		}

		msCV := "xddT7qMNbECeJpTq.6.2"
		form := url.Values{}
		form.Set("data", `{"usePurchaseSdk":true}`)
		form.Set("market", "US")
		form.Set("cV", msCV)
		form.Set("locale", "en-GB")
		form.Set("msaTicket", token)
		form.Set("pageFormat", "full")
		form.Set("urlRef", "https://account.microsoft.com/billing/redeem")
		form.Set("isRedeem", "true")
		form.Set("clientType", "AccountMicrosoftCom")
		form.Set("layout", "Inline")
		form.Set("cssOverride", "AMC")
		form.Set("scenario", "redeem")
		form.Set("timeToInvokeIframe", "4977")
		form.Set("sdkVersion", "VERSION_PLACEHOLDER")

		req, err := http.NewRequest("POST", storeCartURL+"?ms-cv="+msCV+"&market=US&locale=en-GB&clientName=AccountMicrosoftCom",
			strings.NewReader(form.Encode()))
		if err != nil {
			lastErr = fmt.Errorf("request build: %w", err)
			continue
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

		resp, err := c.client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("request failed: %w", err)
			continue
		}

		body, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		resp.Body.Close()

		if resp.StatusCode != 200 {
			lastErr = fmt.Errorf("status %d (final URL: %s)", resp.StatusCode, resp.Request.URL.String())
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			continue
		}

		text := string(body)
		i := strings.Index(text, "window.__STORE_CART_STATE__=")
		if i < 0 {
			preview := ""
			if len(text) > 300 {
				preview = text[:300]
			} else {
				preview = text
			}
			lastErr = fmt.Errorf("store cart state not found (body preview: %s)", preview)
			// Token might be stale - invalidate cache
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			continue
		}

		start := i + len("window.__STORE_CART_STATE__=")
		depth := 0
		end := start
		for ; end < len(text); end++ {
			if text[end] == '{' {
				depth++
			} else if text[end] == '}' {
				depth--
				if depth == 0 {
					end++
					break
				}
			}
		}
		if end <= start {
			lastErr = fmt.Errorf("malformed store cart state JSON")
			continue
		}
		jsonStr := text[start:end]

		var storeData map[string]interface{}
		if err := json.Unmarshal([]byte(jsonStr), &storeData); err != nil {
			lastErr = fmt.Errorf("JSON parse: %w", err)
			continue
		}

		appCtx, _ := storeData["appContext"].(map[string]interface{})
		if appCtx == nil {
			lastErr = fmt.Errorf("no appContext in store state")
			continue
		}

		result := &StoreCartState{
			MsCV:            getStr(appCtx, "cv"),
			CorrelationID:   getStr(appCtx, "correlationId"),
			TrackingID:      getStr(appCtx, "trackingId"),
			VectorID:        getStr(appCtx, "vectorId"),
			AlternativeMuid: getStr(appCtx, "alternativeMuid"),
		}

		c.mu.Lock()
		c.storeState = result
		c.mu.Unlock()
		return result, nil
	}

	return nil, fmt.Errorf("all 3 attempts failed: %v", lastErr)
}

func getStr(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return v
}

func (c *Checker) ValidateCode(code string) CodeResult {
	if len(code) < 5 || strings.Contains(code, " ") {
		return CodeResult{Status: "INVALID", Message: "Invalid code format"}
	}

	token, err := c.GetAuthToken()
	if err != nil {
		return CodeResult{Status: "ERROR", Message: fmt.Sprintf("Failed to get auth token: %v", err)}
	}

	storeState, err := c.GetStoreCartState()
	if err != nil {
		return CodeResult{Status: "ERROR", Message: fmt.Sprintf("Failed to get store cart state: %v", err)}
	}

	payload := map[string]interface{}{
		"market":                   "US",
		"language":                 "en-US",
		"flights":                  []string{"sc_abandonedretry"},
		"tokenIdentifierValue":     code,
		"supportsCsvTypeTokenOnly": false,
		"buyNowScenario":           "redeem",
		"clientContext": map[string]interface{}{
			"client":       "AccountMicrosoftCom",
			"deviceFamily": "Web",
		},
	}

	payloadBytes, _ := json.Marshal(payload)

	req, err := http.NewRequest("POST", redeemURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return CodeResult{Status: "ERROR", Message: fmt.Sprintf("Request error: %v", err)}
	}

	req.Header.Set("Host", "buynow.production.store-web.dynamics.com")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("X-MS-Tracking-Id", storeState.TrackingID)
	req.Header.Set("Sec-Ch-Ua-Platform", `"Windows"`)
	req.Header.Set("Authorization", "WLID1.0=t="+token)
	req.Header.Set("X-MS-Client-Type", "AccountMicrosoftCom")
	req.Header.Set("X-MS-Market", "US")
	req.Header.Set("Sec-Ch-Ua", `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`)
	req.Header.Set("MS-CV", storeState.MsCV)
	req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
	req.Header.Set("X-MS-Reference-Id", strings.ToUpper(uuid.New().String()))
	req.Header.Set("X-MS-Vector-Id", storeState.VectorID)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("X-MS-Correlation-Id", storeState.CorrelationID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Authorization-Muid", storeState.AlternativeMuid)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Origin", "https://www.microsoft.com")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Referer", "https://www.microsoft.com/")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := c.client.Do(req)
	if err != nil {
		return CodeResult{Status: "ERROR", Message: fmt.Sprintf("HTTP error: %v", err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return CodeResult{Status: "ERROR", Message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	var data map[string]interface{}
	if err := json.Unmarshal(body, &data); err != nil {
		return CodeResult{Status: "INVALID", Message: fmt.Sprintf("%s | INVALID", code), ProductTitle: "Unknown", Redeemed: false}
	}

	if tokenType, _ := data["tokenType"].(string); tokenType == "CSV" {
		val, _ := data["value"]
		cur, _ := data["currency"]
		return CodeResult{Status: "BALANCE_CODE", Message: fmt.Sprintf("%s | %v %v", code, val, cur)}
	}

	if errObj, ok := data["error"].(map[string]interface{}); ok {
		codeErr, _ := errObj["code"].(string)
		msgErr, _ := errObj["message"].(string)
		if codeErr == "TooManyRequests" || strings.Contains(strings.ToLower(msgErr), "rate") {
			return CodeResult{Status: "RATE_LIMITED", Message: "Rate Limited"}
		}
	}

	if products, ok := data["products"].([]interface{}); ok && len(products) > 0 {
		var parentTitle, specificTitle string
		for _, p := range products {
			pm, _ := p.(map[string]interface{})
			if pm == nil {
				continue
			}
			ptype, _ := pm["type"].(string)
			title := ""
			if t, ok := pm["title"].(string); ok {
				title = t
			} else if sku, ok := pm["sku"].(map[string]interface{}); ok {
				if t, ok := sku["title"].(string); ok {
					title = t
				}
			}
			if strings.EqualFold(ptype, "games") {
				parentTitle = title
			} else if strings.EqualFold(ptype, "addon") {
				specificTitle = title
			} else {
				kind, _ := pm["kind"].(string)
				kl := strings.ToLower(kind)
				if kl == "consumable" || kl == "durable" || kl == "unmanagedconsumable" {
					specificTitle = title
				}
			}
		}
		if specificTitle == "" {
			if pm, _ := products[0].(map[string]interface{}); pm != nil {
				if t, _ := pm["title"].(string); t != "" {
					specificTitle = t
				}
			}
		}
		if specificTitle == "" {
			specificTitle = "Unknown Title"
		}
		finalTitle := specificTitle
		if parentTitle != "" && parentTitle != specificTitle {
			finalTitle = fmt.Sprintf("%s | %s", specificTitle, parentTitle)
		}
		return CodeResult{
			Status:       "VALID",
			Message:      fmt.Sprintf("%s | %s", code, finalTitle),
			ProductTitle: finalTitle,
			Redeemed:     false,
		}
	}

	if events, ok := data["events"].(map[string]interface{}); ok {
		if cart, ok := events["cart"].([]interface{}); ok {
			for _, event := range cart {
				em, _ := event.(map[string]interface{})
				if edata, ok := em["data"].(map[string]interface{}); ok {
					reason, _ := edata["reason"].(string)
					switch reason {
					case "RedeemTokenAlreadyRedeemed":
						return CodeResult{Status: "REDEEMED", Message: fmt.Sprintf("%s | REDEEMED", code), ProductTitle: "Already Redeemed", Redeemed: true}
					case "RedeemTokenExpired":
						return CodeResult{Status: "EXPIRED", Message: fmt.Sprintf("%s | EXPIRED", code), ProductTitle: "Expired", Redeemed: false}
					case "RedeemTokenGeoFencingError":
						return CodeResult{Status: "REGION_LOCKED", Message: fmt.Sprintf("%s | REGION_LOCKED", code), ProductTitle: "Region Locked", Redeemed: false}
					}
				}
			}
		}
	}

	return CodeResult{Status: "INVALID", Message: fmt.Sprintf("%s | INVALID", code), ProductTitle: "Unknown", Redeemed: false}
}