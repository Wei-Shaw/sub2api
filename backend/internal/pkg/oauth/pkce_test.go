package oauth

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	contractClientID       = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	contractRedirectURI    = "https://platform.claude.com/oauth/code/callback"
	contractScopeOAuth     = "org:create_api_key user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	contractScopeInference = "user:inference"
)

func TestOAuthContractConstants(t *testing.T) {
	require.Equal(t, contractClientID, ClientID)
	require.Equal(t, contractRedirectURI, RedirectURI)
	require.Equal(t, contractScopeOAuth, ScopeOAuth)
	require.Equal(t, contractScopeInference, ScopeInference)
}

func TestBuildAuthorizationURLQueryContract(t *testing.T) {
	tests := []struct {
		name      string
		state     string
		challenge string
		scope     string
	}{
		{name: "oauth_scope", state: "state_abc-123", challenge: "challenge_abc-123", scope: contractScopeOAuth},
		{name: "inference_scope", state: "state-value", challenge: "challenge-value", scope: contractScopeInference},
		{name: "scope_round_trip", state: "state-value", challenge: "challenge-value", scope: "user:profile user:inference"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			authURL := BuildAuthorizationURL(tc.state, tc.challenge, tc.scope)
			parsed, err := url.Parse(authURL)
			require.NoError(t, err)
			require.Equal(t, "https", parsed.Scheme)
			require.Equal(t, "claude.com", parsed.Host)
			require.Equal(t, "/cai/oauth/authorize", parsed.Path)

			values, err := url.ParseQuery(parsed.RawQuery)
			require.NoError(t, err)
			require.Len(t, values, 8, "must not drop or duplicate query parameters")
			for key, value := range values {
				require.Len(t, value, 1, "query parameter %q must appear exactly once", key)
			}
			require.Equal(t, "true", values.Get("code"))
			require.Equal(t, contractClientID, values.Get("client_id"))
			require.Equal(t, "code", values.Get("response_type"))
			require.Equal(t, contractRedirectURI, values.Get("redirect_uri"))
			require.Equal(t, tc.scope, values.Get("scope"))
			require.Equal(t, tc.challenge, values.Get("code_challenge"))
			require.Equal(t, "S256", values.Get("code_challenge_method"))
			require.Equal(t, tc.state, values.Get("state"))
		})
	}
}

func TestGenerateCodeChallengeRFC7636Vector(t *testing.T) {
	// RFC 7636 Appendix B.
	require.Equal(t,
		"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		GenerateCodeChallenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
	)
	require.Equal(t,
		"47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU",
		GenerateCodeChallenge(""),
	)
}

func TestGenerateOAuthRandomValuesContract(t *testing.T) {
	t.Run("code_verifier", func(t *testing.T) {
		seen := make(map[string]struct{}, 16)
		validVerifier := regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
		for range 16 {
			verifier, err := GenerateCodeVerifier()
			require.NoError(t, err)
			require.Len(t, verifier, 43)
			require.Regexp(t, validVerifier, verifier, "verifier must contain only RFC 7636 unreserved characters")
			raw, err := base64.RawURLEncoding.DecodeString(verifier)
			require.NoError(t, err)
			require.Len(t, raw, 32)
			_, duplicate := seen[verifier]
			require.False(t, duplicate, "verifier must be fresh")
			seen[verifier] = struct{}{}
		}
	})

	t.Run("state", func(t *testing.T) {
		seen := make(map[string]struct{}, 16)
		for range 16 {
			state, err := GenerateState()
			require.NoError(t, err)
			require.Len(t, state, 43)
			raw, err := base64.RawURLEncoding.DecodeString(state)
			require.NoError(t, err)
			require.Len(t, raw, 32)
			_, duplicate := seen[state]
			require.False(t, duplicate, "state must be fresh")
			seen[state] = struct{}{}
		}
	})

	t.Run("session_id", func(t *testing.T) {
		seen := make(map[string]struct{}, 16)
		for range 16 {
			sessionID, err := GenerateSessionID()
			require.NoError(t, err)
			require.Len(t, sessionID, 32)
			require.Equal(t, strings.ToLower(sessionID), sessionID)
			raw, err := hex.DecodeString(sessionID)
			require.NoError(t, err)
			require.Len(t, raw, 16)
			_, duplicate := seen[sessionID]
			require.False(t, duplicate, "session ID must be fresh")
			seen[sessionID] = struct{}{}
		}
	})

	t.Run("random_bytes_lengths", func(t *testing.T) {
		for _, n := range []int{0, 1, 16, 32} {
			value, err := GenerateRandomBytes(n)
			require.NoError(t, err)
			require.Len(t, value, n)
		}
	})
}
