package service

import (
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

func TestResolveDegradeCheckTarget(t *testing.T) {
	cases := []struct {
		name        string
		account     *Account
		apiOverride string
		wantBaseURL string
		wantAPI     lmfpd.API
		wantErr     bool
	}{
		{
			name: "anthropic apikey defaults to messages",
			account: &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test"},
			},
			wantBaseURL: defaultAnthropicDegradeCheckBaseURL,
			wantAPI:     lmfpd.APIMessages,
		},
		{
			name: "anthropic apikey keeps custom base url",
			account: &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.com"},
			},
			wantBaseURL: "https://relay.example.com",
			wantAPI:     lmfpd.APIMessages,
		},
		{
			name: "openai official host uses responses",
			account: &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test"},
			},
			wantBaseURL: "https://api.openai.com",
			wantAPI:     lmfpd.APIResponses,
		},
		{
			name: "openai relay uses chat completions",
			account: &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.com/v1"},
			},
			wantBaseURL: "https://relay.example.com/v1",
			wantAPI:     lmfpd.APIChatCompletions,
		},
		{
			name: "gemini apikey uses gemini protocol",
			account: &Account{
				Platform:    PlatformGemini,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "gemini-key"},
			},
			wantBaseURL: defaultGeminiDegradeCheckBaseURL,
			wantAPI:     lmfpd.APIGemini,
		},
		{
			name: "explicit override wins",
			account: &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test"},
			},
			apiOverride: "chat_completions",
			wantBaseURL: "https://api.openai.com",
			wantAPI:     lmfpd.APIChatCompletions,
		},
		{
			name: "oauth account rejected",
			account: &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeOAuth,
				Credentials: map[string]any{"access_token": "token"},
			},
			wantErr: true,
		},
		{
			name: "missing api key rejected",
			account: &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{},
			},
			wantErr: true,
		},
		{
			name: "antigravity rejected",
			account: &Account{
				Platform:    PlatformAntigravity,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example.com"},
			},
			wantErr: true,
		},
		{
			name: "unknown protocol override rejected",
			account: &Account{
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "sk-test"},
			},
			apiOverride: "grpc",
			wantErr:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, apiKey, api, err := resolveDegradeCheckTarget(tc.account, tc.apiOverride)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got base=%q api=%q", baseURL, api)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if baseURL != tc.wantBaseURL {
				t.Errorf("base url = %q, want %q", baseURL, tc.wantBaseURL)
			}
			if api != tc.wantAPI {
				t.Errorf("api = %q, want %q", api, tc.wantAPI)
			}
			if apiKey == "" {
				t.Error("api key should be resolved")
			}
		})
	}
}

func TestSupportsDegradeCheck(t *testing.T) {
	supported := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test"},
	}
	if !SupportsDegradeCheck(supported) {
		t.Error("apikey account with api_key should be supported")
	}
	if SupportsDegradeCheck(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}) == false {
		t.Error("openai oauth account should be supported")
	}
	if SupportsDegradeCheck(&Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}) {
		t.Error("non-openai oauth account should not be supported yet")
	}
	if SupportsDegradeCheck(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}) {
		t.Error("account without api_key should not be supported")
	}
	parentID := int64(1)
	shadow := &Account{
		Platform:        PlatformOpenAI,
		Type:            AccountTypeAPIKey,
		Credentials:     map[string]any{"api_key": "sk-test"},
		ParentAccountID: &parentID,
	}
	if SupportsDegradeCheck(shadow) {
		t.Error("shadow account should not be supported")
	}
}

func TestDegradeCheckModelMatching(t *testing.T) {
	cases := []struct {
		name      string
		requested string
		candidate DegradeCheckCandidate
		want      bool
	}{
		{"exact", "gpt-5.6-luna", DegradeCheckCandidate{Model: "gpt-5.6-luna", DisplayName: "gpt-5.6-luna"}, true},
		{"case and prefix", "GPT-5.6-Luna", DegradeCheckCandidate{Model: "gpt-5.6-luna"}, true},
		{"models prefix", "models/gemini-3-pro", DegradeCheckCandidate{Model: "gemini-3-pro"}, true},
		{"display alias", "gpt-6-astra", DegradeCheckCandidate{Model: "gpt-6-astra", DisplayName: "gpt-6-astra/6.1-sol"}, true},
		{"different model", "gpt-6.3-astra", DegradeCheckCandidate{Model: "gpt-5.6-luna", DisplayName: "gpt-5.6-luna"}, false},
		{"empty requested", "", DegradeCheckCandidate{Model: "gpt-5.6-luna"}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := degradeCheckModelMatches(tc.requested, tc.candidate); got != tc.want {
				t.Errorf("degradeCheckModelMatches(%q, %+v) = %v, want %v", tc.requested, tc.candidate, got, tc.want)
			}
		})
	}
}

func TestEvaluateDegradeSuspect(t *testing.T) {
	out := &DegradeCheckResult{
		Prediction: "gpt-5.6-luna",
		Candidates: []DegradeCheckCandidate{{Model: "gpt-5.6-luna", DisplayName: "gpt-5.6-luna"}},
	}
	evaluateDegradeSuspect(out, "gpt-6.3-astra")
	if !out.DegradeSuspect {
		t.Error("mismatched model should be flagged as suspect")
	}
	if out.EffectiveModel != "gpt-6.3-astra" {
		t.Errorf("effective model = %q", out.EffectiveModel)
	}

	matched := &DegradeCheckResult{
		Prediction: "gpt-5.6-luna",
		Candidates: []DegradeCheckCandidate{{Model: "gpt-5.6-luna", DisplayName: "gpt-5.6-luna"}},
	}
	evaluateDegradeSuspect(matched, "gpt-5.6-luna")
	if matched.DegradeSuspect {
		t.Error("matched model should not be flagged")
	}

	empty := &DegradeCheckResult{}
	evaluateDegradeSuspect(empty, "gpt-6.3-astra")
	if empty.DegradeSuspect {
		t.Error("result without candidates should not be flagged")
	}
}

func TestCreateOpenAITestPayloadOptions(t *testing.T) {
	def := createOpenAITestPayload("gpt-5.6", true)
	if _, ok := def["instructions"]; !ok {
		t.Error("default payload should keep Codex instructions")
	}

	custom := createOpenAITestPayload("gpt-5.6", true, AccountTestOptions{
		RawPrompt:        "write 300 integers",
		OmitInstructions: true,
	})
	if _, ok := custom["instructions"]; ok {
		t.Error("OmitInstructions should drop instructions")
	}
	input, ok := custom["input"].([]map[string]any)
	if !ok || len(input) != 1 {
		t.Fatalf("unexpected input payload: %#v", custom["input"])
	}
	content, ok := input[0]["content"].([]map[string]any)
	if !ok || len(content) != 1 || content[0]["text"] != "write 300 integers" {
		t.Errorf("custom prompt not applied: %#v", input[0])
	}
}
