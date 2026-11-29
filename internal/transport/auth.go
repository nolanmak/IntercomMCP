package transport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var client = &http.Client{Timeout: 30 * time.Second}

// HTTP calls a hub endpoint with an optional device token.
func HTTP(hub, token, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimRight(hub, "/")+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message != "" {
			return fmt.Errorf("%s: %s", e.Error, e.Message)
		}
		return fmt.Errorf("hub returned %s", resp.Status)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// AuthConfig is the hub's /v1/auth/config answer.
type AuthConfig struct {
	GitHubClientID   string `json:"github_client_id"`
	MinClientVersion string `json:"min_client_version"`
}

// Exchange is the hub's /v1/auth/exchange answer.
type Exchange struct {
	Token    string `json:"token"`
	UserID   int64  `json:"user_id"`
	Login    string `json:"login"`
	Machine  string `json:"machine"`
	DeviceID string `json:"device_id"`
}

// GitHubDeviceFlow runs the OAuth device flow (no scopes) and returns an
// access token. prompt is called with the code and URL to show the user.
func GitHubDeviceFlow(clientID string, prompt func(code, uri string)) (string, error) {
	form := url.Values{"client_id": {clientID}, "scope": {""}}
	var dc struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		Interval        int    `json:"interval"`
		ExpiresIn       int    `json:"expires_in"`
		Error           string `json:"error"`
	}
	if err := postForm("https://github.com/login/device/code", form, &dc); err != nil {
		return "", err
	}
	if dc.Error != "" || dc.DeviceCode == "" {
		return "", fmt.Errorf("github device flow: %s (is device flow enabled on the hub's OAuth App?)", dc.Error)
	}
	prompt(dc.UserCode, dc.VerificationURI)
	interval := time.Duration(max(dc.Interval, 5)) * time.Second
	deadline := time.Now().Add(time.Duration(max(dc.ExpiresIn, 300)) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(interval)
		var tok struct {
			AccessToken string `json:"access_token"`
			Error       string `json:"error"`
		}
		err := postForm("https://github.com/login/oauth/access_token", url.Values{
			"client_id":   {clientID},
			"device_code": {dc.DeviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &tok)
		if err != nil {
			return "", err
		}
		switch tok.Error {
		case "":
			if tok.AccessToken != "" {
				return tok.AccessToken, nil
			}
		case "authorization_pending":
		case "slow_down":
			interval += 5 * time.Second
		default:
			return "", fmt.Errorf("github: %s", tok.Error)
		}
	}
	return "", fmt.Errorf("github device code expired")
}

func postForm(u string, form url.Values, out any) error {
	req, _ := http.NewRequest("POST", u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}
