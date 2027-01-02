package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	predictionConfigURL = "https://chatgpt.com/backend-api/wham/predictions/config"
	predictionConfigTTL = 15 * time.Minute
	predictionRetryTTL  = 30 * time.Second
	predictionStaleTTL  = time.Hour
	predictionBodyLimit = 256 << 10
)

var ErrPredictionAccountUnavailable = errors.New("no schedulable OpenAI OAuth account in group")
var errPredictionConfig = errors.New("prediction configuration unavailable")

// Immutable after publication. Only the original JSON is returned to clients.
type predictionConfig struct {
	Prompt           string `json:"prompt"`
	PromptWithSchema string `json:"prompt_with_schema"`
	body             []byte
	fetched          time.Time
}

type predictionEntry struct {
	config  *predictionConfig
	err     error
	retryAt time.Time
}

type predictionCache struct {
	mu      sync.Mutex
	entries map[int64]predictionEntry
	flight  singleflight.Group
}

func (c *predictionCache) read(group int64) predictionEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[group]
}

func (c *predictionCache) store(group int64, entry predictionEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[int64]predictionEntry)
	}
	if _, ok := c.entries[group]; !ok && len(c.entries) >= 128 {
		for id := range c.entries {
			delete(c.entries, id)
			break
		}
	}
	c.entries[group] = entry
}

// Keep failures alongside stale data. A stale prompt may be served for availability
// but must never authorize a waiver. Each waiter has its own cancellation budget.
func (s *OpenAIGatewayService) predictionConfigForGroup(ctx context.Context, group int64) predictionEntry {
	if s == nil || group <= 0 {
		return predictionEntry{err: ErrPredictionAccountUnavailable}
	}
	cache := &s.predictions
	if entry := cache.read(group); time.Now().Before(entry.retryAt) {
		return entry
	}
	done := cache.flight.DoChan(strconv.FormatInt(group, 10), func() (any, error) {
		entry := cache.read(group)
		if time.Now().Before(entry.retryAt) {
			return entry, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
		defer cancel()
		config, err := s.fetchPredictionConfig(fetchCtx, group)
		if err == nil {
			entry = predictionEntry{config: config, retryAt: config.fetched.Add(predictionConfigTTL)}
		} else {
			entry.err = err
			entry.retryAt = time.Now().Add(predictionRetryTTL)
		}
		cache.store(group, entry)
		return entry, nil
	})
	select {
	case <-ctx.Done():
		return predictionEntry{err: ctx.Err()}
	case result := <-done:
		return result.Val.(predictionEntry)
	}
}

func (s *OpenAIGatewayService) CodexPredictionConfig(ctx context.Context, group int64) ([]byte, error) {
	entry := s.predictionConfigForGroup(ctx, group)
	if entry.config != nil && time.Since(entry.config.fetched) < predictionStaleTTL {
		return entry.config.body, nil
	}
	return nil, entry.err
}

func (s *OpenAIGatewayService) fetchPredictionConfig(ctx context.Context, group int64) (*predictionConfig, error) {
	if s.accountRepo == nil || s.httpUpstream == nil {
		return nil, errPredictionConfig
	}
	accounts, err := s.accountRepo.ListSchedulableByGroupID(ctx, group)
	if err != nil {
		return nil, errPredictionConfig
	}
	for i := range accounts {
		a := &accounts[i]
		if !a.IsOpenAIOAuth() || !a.IsSchedulable() || a.IsShadow() || a.IsOpenAIAgentIdentity() {
			continue
		}
		proxy := ""
		if a.ProxyID != nil {
			if a.Proxy == nil {
				continue
			}
			proxy = a.Proxy.URL()
		}
		token, _, err := s.GetAccessToken(ctx, a)
		if err != nil || strings.TrimSpace(token) == "" {
			continue
		}
		req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI), http.MethodGet, predictionConfigURL, nil)
		if err != nil {
			return nil, errPredictionConfig
		}
		req.Header, err = s.buildOpenAIAuthenticationHeaders(ctx, a, token)
		if err != nil {
			return nil, errPredictionConfig
		}
		setOpenAIChatGPTAccountHeaders(req.Header, a)
		identity := resolveCodexOutboundIdentity(a.GetOpenAIUserAgent())
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", identity.userAgent)
		req.Header.Set("Originator", identity.originator)
		req.Header.Set("Version", identity.version)
		var resp *http.Response
		handled := false
		if s.pluginManager != nil {
			resp, handled, err = s.pluginManager.RoundTripOpenAIOAuth(ctx, req, proxy, a)
		}
		if !handled {
			resp, err = s.httpUpstream.Do(req, proxy, a.ID, a.Concurrency)
		}
		if err != nil || resp == nil {
			return nil, errPredictionConfig
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errPredictionConfig
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, predictionBodyLimit+1))
		var config predictionConfig
		if err != nil || len(body) > predictionBodyLimit || json.Unmarshal(body, &config) != nil ||
			(strings.TrimSpace(config.Prompt) == "" && strings.TrimSpace(config.PromptWithSchema) == "") {
			return nil, errPredictionConfig
		}
		config.body = body
		config.fetched = time.Now()
		return &config, nil
	}
	return nil, ErrPredictionAccountUnavailable
}
