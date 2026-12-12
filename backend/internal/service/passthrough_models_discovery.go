package service

import (
	"context"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	passthroughDiscoveryConcurrency = 8
	passthroughDiscoveryBudget      = 3 * time.Second
	passthroughModelCacheTTL        = time.Minute
	passthroughModelFailureTTL      = 15 * time.Second
)

// discoverAccountCatalogs fetches candidate account catalogs within one shared
// budget. Accounts that do not answer in time stay nil, so callers keep their
// local fallback for them. Only this function writes the returned slice.
func discoverAccountCatalogs(ctx context.Context, accounts []Account, candidates []int, fetch func(context.Context, *Account) []string) ([][]string, bool) {
	catalogs := make([][]string, len(accounts))
	if len(candidates) == 0 {
		return catalogs, true
	}
	order := slices.Clone(candidates)
	// Slow high-priority accounts must not monopolize every refresh window.
	rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })

	ctx, cancel := context.WithTimeout(ctx, passthroughDiscoveryBudget)
	defer cancel()
	type catalogResult struct {
		index int
		ids   []string
	}
	results := make(chan catalogResult, len(order))
	slots := make(chan struct{}, passthroughDiscoveryConcurrency)
	started := 0
	complete := true
start:
	for _, i := range order {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			complete = false
			break start
		}
		started++
		// Each worker gets its own copy: account methods cache internal state.
		account := accounts[i]
		go func() {
			defer func() { <-slots }()
			results <- catalogResult{index: i, ids: fetch(ctx, &account)}
		}()
	}
	remaining := started
	for remaining > 0 {
		select {
		case result := <-results:
			catalogs[result.index] = result.ids
			remaining--
		case <-ctx.Done():
		drain:
			for remaining > 0 {
				select {
				case result := <-results:
					catalogs[result.index] = result.ids
					remaining--
				default:
					break drain
				}
			}
			return catalogs, false
		}
	}
	if complete {
		for _, i := range candidates {
			if catalogs[i] == nil {
				complete = false
				break
			}
		}
	}
	return catalogs, complete
}
