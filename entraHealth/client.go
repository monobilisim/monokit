package entraHealth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const maxBodyBytes = 1 << 20

// AADSTS7000222: the client secret has expired.
const codeSecretExpired = 7000222

// tokenError is a token endpoint's OAuth error response.
type tokenError struct {
	Status      int
	Code        string // OAuth "error", e.g. invalid_client
	Description string // first line of error_description
	Codes       []int  // AADSTS numbers, Entra ID only
}

func (e *tokenError) Error() string {
	msg := e.Code
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", e.Status)
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

func (e *tokenError) expired() bool {
	return slices.Contains(e.Codes, codeSecretExpired)
}

// graphError is a non-2xx answer from Microsoft Graph.
type graphError struct {
	Status  int
	Code    string
	Message string
}

func (e *graphError) Error() string {
	msg := fmt.Sprintf("HTTP %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// isTransient tells failures that may clear on their own (network trouble,
// throttling, server errors) from answers that will not change until someone
// fixes the app or the config.
func isTransient(err error) bool {
	var te *tokenError
	if errors.As(err, &te) {
		return te.Status == http.StatusTooManyRequests || te.Status >= 500
	}
	var ge *graphError
	if errors.As(err, &ge) {
		return ge.Status == http.StatusTooManyRequests || ge.Status >= 500
	}
	return true
}

// requestToken runs the client credentials grant. It only proves that the
// secret is accepted: the access token's own exp is its 60-90 minute
// lifetime, not the secret's expiry.
func requestToken(ctx context.Context, client *http.Client, t target, scope, resource string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", t.ClientID)
	form.Set("client_secret", t.secret)
	if scope != "" {
		form.Set("scope", scope)
	}
	if resource != "" {
		form.Set("resource", resource)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", redactURLError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read token response: %w", err)
	}

	var parsed struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		ErrorCodes       []int  `json:"error_codes"`
	}
	_ = json.Unmarshal(body, &parsed)

	if resp.StatusCode < 200 || resp.StatusCode > 299 || parsed.Error != "" {
		return "", &tokenError{
			Status:      resp.StatusCode,
			Code:        parsed.Error,
			Description: firstLine(parsed.ErrorDescription),
			Codes:       parsed.ErrorCodes,
		}
	}
	if parsed.AccessToken == "" {
		return "", fmt.Errorf("token endpoint answered HTTP %d without an access_token", resp.StatusCode)
	}
	return parsed.AccessToken, nil
}

type passwordCredential struct {
	DisplayName string     `json:"displayName"`
	Hint        string     `json:"hint"`
	KeyID       string     `json:"keyId"`
	EndDateTime *time.Time `json:"endDateTime"`
}

type application struct {
	DisplayName         string               `json:"displayName"`
	PasswordCredentials []passwordCredential `json:"passwordCredentials"`
}

// fetchApplication reads the app registration, which needs the
// Application.Read.All application permission.
func fetchApplication(ctx context.Context, client *http.Client, graphURL, token, clientID string) (*application, error) {
	u := fmt.Sprintf("%s/v1.0/applications(appId='%s')?$select=displayName,passwordCredentials",
		strings.TrimRight(graphURL, "/"), url.PathEscape(clientID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, redactURLError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read Graph response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		return nil, &graphError{Status: resp.StatusCode, Code: e.Error.Code, Message: firstLine(e.Error.Message)}
	}

	var app application
	if err := json.Unmarshal(body, &app); err != nil {
		return nil, fmt.Errorf("parse Graph response: %w", err)
	}
	return &app, nil
}

// graphProblem explains a Graph failure in terms of what to do about it.
func graphProblem(err error) string {
	var ge *graphError
	if errors.As(err, &ge) {
		switch ge.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return "Microsoft Graph refused to show the app registration (" + ge.Error() + "). " +
				"Grant the app the Application.Read.All application permission with admin consent, or set expires_at."
		case http.StatusNotFound:
			return "Microsoft Graph has no app registration with this client_id in this tenant (" + ge.Error() + "). " +
				"Use the tenant the app is registered in, or set expires_at."
		}
	}
	return "reading the expiry from Microsoft Graph failed: " + err.Error()
}

// pickCredential finds the configured secret among the app's secrets by its
// hint, the first three characters Graph reports for each one. When the hint
// matches none (or several), the earliest-expiring candidate is used, so the
// alarm comes early rather than late.
func pickCredential(creds []passwordCredential, secret string) (*passwordCredential, bool) {
	if len(creds) == 0 {
		return nil, false
	}
	var matches []passwordCredential
	if len(secret) >= 3 {
		for _, c := range creds {
			if c.Hint != "" && c.Hint == secret[:3] {
				matches = append(matches, c)
			}
		}
	}
	identified := len(matches) > 0
	if !identified {
		matches = creds
	}
	best := matches[0]
	for _, c := range matches[1:] {
		if expiresBefore(c, best) {
			best = c
		}
	}
	return &best, identified
}

// expiresBefore orders credentials by end date, with no end date last.
func expiresBefore(a, b passwordCredential) bool {
	if a.EndDateTime == nil {
		return false
	}
	if b.EndDateTime == nil {
		return true
	}
	return a.EndDateTime.Before(*b.EndDateTime)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// redactURLError drops the URL from a transport error. The request carries no
// secret in its URL, but the error reads better without the full address.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
