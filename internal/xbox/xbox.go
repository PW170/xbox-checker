package xbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

const (
	xblAuthURL  = "https://user.auth.xboxlive.com/user/authenticate"
	xstsAuthURL = "https://xsts.auth.xboxlive.com/xsts/authorize"
	msgURL      = "https://xblmessaging.xboxlive.com/network/xbox/users/me/conversations/users/xuid(0)?maxItems=100"
)

type XBLResponse struct {
	Token         string `json:"Token"`
	DisplayClaims struct {
		Xui []struct {
			UHS string `json:"uhs"`
		} `json:"xui"`
	} `json:"DisplayClaims"`
}

type XSTSResponse struct {
	Token string `json:"Token"`
}

func AuthenticateXBL(client *http.Client, msToken string) (uhs, userToken string, err error) {
	payload := map[string]interface{}{
		"Properties": map[string]interface{}{
			"AuthMethod": "RPS",
			"SiteName":   "user.auth.xboxlive.com",
			"RpsTicket":  msToken,
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}

	body, err := jsonPost(client, xblAuthURL, payload)
	if err != nil {
		return "", "", err
	}

	var xblResp XBLResponse
	if err := json.Unmarshal(body, &xblResp); err != nil {
		return "", "", fmt.Errorf("XBL parse: %w", err)
	}
	if len(xblResp.DisplayClaims.Xui) == 0 {
		return "", "", fmt.Errorf("no XUI claims")
	}

	uhs = xblResp.DisplayClaims.Xui[0].UHS
	userToken = xblResp.Token
	if uhs == "" || userToken == "" {
		return "", "", fmt.Errorf("empty XBL token or UHS")
	}
	return uhs, userToken, nil
}

func AuthenticateXSTS(client *http.Client, userToken string) (xstsToken string, err error) {
	payload := map[string]interface{}{
		"Properties": map[string]interface{}{
			"SandboxId":  "RETAIL",
			"UserTokens": []string{userToken},
		},
		"RelyingParty": "http://xboxlive.com",
		"TokenType":    "JWT",
	}

	body, err := jsonPost(client, xstsAuthURL, payload)
	if err != nil {
		return "", err
	}

	var xstsResp XSTSResponse
	if err := json.Unmarshal(body, &xstsResp); err != nil {
		return "", fmt.Errorf("XSTS parse: %w", err)
	}
	if xstsResp.Token == "" {
		return "", fmt.Errorf("empty XSTS token")
	}
	return xstsResp.Token, nil
}

func FetchMessages(client *http.Client, authHeader string) (interface{}, error) {
	req, err := http.NewRequest("GET", msgURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("x-xbl-contract-version", "1")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("messages status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, err
	}

	var raw interface{}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func jsonPost(client *http.Client, url string, payload interface{}) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("post %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("post %s: status %d", url, resp.StatusCode)
	}

	return io.ReadAll(io.LimitReader(resp.Body, 10<<20))
}