package entraHealth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/monobilisim/monokit/common/healthdb"
	"github.com/rs/zerolog/log"
)

const (
	stateModule  = "entraHealth"
	resultPrefix = "result:"
	notifyPrefix = "notify:"

	maxParallelChecks = 8
)

// store keeps cached results and alarm progress between runs.
type store interface {
	Get(key string) (value string, nextCheckAt *time.Time, found bool)
	Put(key, value string, nextCheckAt *time.Time)
	Delete(key string)
	Keys() []string
}

type healthDBStore struct{}

func (healthDBStore) Get(key string) (string, *time.Time, bool) {
	v, _, next, found, err := healthdb.GetJSON(stateModule, key)
	if err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to read state")
		return "", nil, false
	}
	return v, next, found
}

func (healthDBStore) Put(key, value string, nextCheckAt *time.Time) {
	if err := healthdb.PutJSON(stateModule, key, value, nextCheckAt, time.Now()); err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to save state")
	}
}

func (healthDBStore) Delete(key string) {
	if err := healthdb.Delete(stateModule, key); err != nil {
		log.Error().Err(err).Str("component", stateModule).Str("key", key).Msg("Failed to delete state")
	}
}

func (healthDBStore) Keys() []string {
	keys, err := healthdb.Keys(stateModule)
	if err != nil {
		log.Error().Err(err).Str("component", stateModule).Msg("Failed to list state")
	}
	return keys
}

type cachedResult struct {
	Fingerprint string    `json:"fingerprint"`
	Result      AppResult `json:"result"`
}

// runChecks checks every target, reusing a cached result while it is fresh
// and the app's config has not changed.
func runChecks(targets []target, cfg Config, st store, now time.Time) []AppResult {
	results := make([]AppResult, len(targets))
	fresh := make([]bool, len(targets))
	client := &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second}

	var wg sync.WaitGroup
	sem := make(chan struct{}, maxParallelChecks)
	for i, t := range targets {
		if r, ok := loadCached(st, t, now); ok {
			results[i] = r
			continue
		}
		fresh[i] = true
		wg.Add(1)
		go func(i int, t target) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// Each request has the client timeout; this bounds the whole check.
			ctx, cancel := context.WithTimeout(context.Background(), 3*client.Timeout)
			defer cancel()
			results[i] = checkApp(ctx, client, t, now)
		}(i, t)
	}
	wg.Wait()

	interval := time.Duration(*cfg.CheckIntervalMinutes) * time.Minute
	for i, t := range targets {
		r := results[i]
		if !fresh[i] || r.Transient || t.Err != "" || interval <= 0 {
			continue
		}
		data, err := json.Marshal(cachedResult{Fingerprint: t.fingerprint(), Result: r})
		if err != nil {
			continue
		}
		next := now.Add(interval)
		st.Put(resultPrefix+t.Name, string(data), &next)
	}
	return results
}

func loadCached(st store, t target, now time.Time) (AppResult, bool) {
	if t.Err != "" {
		return AppResult{}, false
	}
	raw, next, found := st.Get(resultPrefix + t.Name)
	if !found || next == nil || !now.Before(*next) {
		return AppResult{}, false
	}
	var c cachedResult
	if err := json.Unmarshal([]byte(raw), &c); err != nil || c.Fingerprint != t.fingerprint() {
		return AppResult{}, false
	}
	return c.Result, true
}

// checkApp asks the token endpoint whether the secret is accepted, then reads
// when it expires: from the config if expires_at is set, otherwise from
// Microsoft Graph.
func checkApp(ctx context.Context, client *http.Client, t target, now time.Time) AppResult {
	r := AppResult{Name: t.Name, ClientID: t.ClientID, Endpoint: hostOf(t.TokenURL), CheckedAt: now}
	if t.Err != "" {
		r.Problem = "config: " + t.Err
		return r
	}
	if t.ExpiresAt != nil {
		exp := *t.ExpiresAt
		r.ExpiresAt = &exp
		r.ExpirySource = SourceConfig
	}

	token, err := requestToken(ctx, client, t, t.Scope, t.Resource)
	if err != nil {
		var te *tokenError
		if errors.As(err, &te) && te.expired() {
			r.Expired = true
			return r
		}
		r.Transient = isTransient(err)
		if r.Transient {
			r.Problem = "token request failed: " + err.Error()
		} else {
			r.Problem = "the token endpoint rejected the credentials: " + err.Error()
		}
		return r
	}
	r.TokenOK = true
	if t.GraphURL == "" {
		return r
	}

	// The check's own token may be for another API; Graph needs its own.
	if gs := graphScope(t.GraphURL); t.Scope != gs || t.Resource != "" {
		token, err = requestToken(ctx, client, t, gs, "")
		if err != nil {
			r.Problem = "getting a Microsoft Graph token failed: " + err.Error()
			r.Transient = isTransient(err)
			return r
		}
	}

	app, err := fetchApplication(ctx, client, t.GraphURL, token, t.ClientID)
	if err != nil {
		r.Problem = graphProblem(err)
		r.Transient = isTransient(err)
		return r
	}
	r.AppName = app.DisplayName

	cred, identified := pickCredential(app.PasswordCredentials, t.secret)
	if cred == nil {
		r.Problem = "Microsoft Graph lists no client secrets for this app"
		return r
	}
	r.ExpirySource = SourceGraph
	r.SecretName = cred.DisplayName
	r.SecretHint = cred.Hint
	if cred.EndDateTime == nil {
		r.NeverExpires = true
	} else {
		exp := cred.EndDateTime.UTC()
		r.ExpiresAt = &exp
	}
	if !identified && len(app.PasswordCredentials) > 1 {
		r.Note = fmt.Sprintf("the configured secret could not be told apart from the app's %d secrets; the earliest-expiring one is tracked", len(app.PasswordCredentials))
	}
	return r
}

func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}
