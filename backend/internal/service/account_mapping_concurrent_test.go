//go:build unit

package service

import (
	"sync"
	"testing"
)

func concurrentMappingReaderAccount() *Account {
	return &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"model_mapping":              map[string]any{"public": "physical"},
		credKeyHeaderOverrideEnabled: true,
		credKeyHeaderOverrides:       map[string]any{"X-Lab": "test"},
	}}
}

func TestConcurrentAccountMappingReaders(t *testing.T) {
	for _, mode := range []string{"cold", "prepared", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			account := concurrentMappingReaderAccount()
			if mode != "cold" {
				account.PrepareSharedSnapshot()
			}
			if mode == "replaced" {
				account.Credentials = concurrentMappingReaderAccount().Credentials
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 16 {
				wg.Go(func() {
					<-start
					for range 64 {
						if got, ok := account.ResolveMappedModel("public"); !ok || got != "physical" {
							t.Errorf("bad model mapping: %q", got)
							return
						}
						if account.GetHeaderOverrides()["x-lab"] != "test" {
							t.Error("lost header mapping")
							return
						}
					}
				})
			}
			close(start)
			wg.Wait()
		})
	}
}
