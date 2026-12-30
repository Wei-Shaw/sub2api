package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeCodeRequestKeepsItsIdentityAfterOtherClients(t *testing.T) {
	sdkHeaders := func(ua string, stainless Fingerprint) http.Header {
		h := http.Header{}
		h.Set("User-Agent", ua)
		h.Set("X-Stainless-Lang", stainless.StainlessLang)
		h.Set("X-Stainless-Package-Version", stainless.StainlessPackageVersion)
		h.Set("X-Stainless-OS", stainless.StainlessOS)
		h.Set("X-Stainless-Arch", stainless.StainlessArch)
		h.Set("X-Stainless-Runtime", stainless.StainlessRuntime)
		h.Set("X-Stainless-Runtime-Version", stainless.StainlessRuntimeVersion)
		return h
	}
	python := Fingerprint{StainlessLang: "python", StainlessPackageVersion: "0.200.0", StainlessOS: "MacOS",
		StainlessArch: "x64", StainlessRuntime: "CPython", StainlessRuntimeVersion: "3.14.0"}
	js := Fingerprint{StainlessLang: "js", StainlessPackageVersion: "0.60.0", StainlessOS: "MacOS",
		StainlessArch: "x64", StainlessRuntime: "deno", StainlessRuntimeVersion: "2.6.0"}
	newer := Fingerprint{UserAgent: "claude-cli/2.9.0 (external, cli)", StainlessLang: "js", StainlessPackageVersion: "0.300.1", StainlessOS: "Windows",
		StainlessArch: "x64", StainlessRuntime: "node", StainlessRuntimeVersion: "v99.1.0"}
	current := newer
	current.UserAgent = "claude-cli/" + claude.CLICurrentVersion + " (external, cli)"

	otherClients := map[string]http.Header{
		"no user agent":  {},
		"curl":           headersWithUA("curl/8.14.1"),
		"python sdk":     sdkHeaders("Anthropic/Python 0.200.0", python),
		"js sdk":         sdkHeaders("Anthropic/JS 0.60.0", js),
		"other product":  sdkHeaders("some-sdk/1.2.3 (node)", js),
		"cli ua, python": sdkHeaders(newer.UserAgent, python),
	}
	stored := map[string]Fingerprint{
		"curl": {UserAgent: "curl/8.14.1", StainlessLang: "js", StainlessPackageVersion: "0.94.0", StainlessOS: "Linux",
			StainlessArch: "arm64", StainlessRuntime: "node", StainlessRuntimeVersion: "v24.3.0"},
		"python sdk heads": func() Fingerprint { fp := python; fp.UserAgent = defaultFingerprint().UserAgent; return fp }(),
	}

	send := func(t *testing.T, cache IdentityCache, headers http.Header, countTokens, mimic bool) (http.Header, string) {
		svc := &GatewayService{cfg: &config.Config{}, identityService: NewIdentityService(cache)}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Request.Header = headers.Clone()
		account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{"account_uuid": "acc-1"}}
		body := []byte(`{"model":"claude-haiku-4-5","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.81; cc_entrypoint=cli; cch=00000;"}],"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"\",\"session_id\":\"0b0f4f6e-6c1c-4a53-9c43-3c2f6a5d9b01\"}"},"messages":[{"role":"user","content":"hi"}]}`)
		var req *http.Request
		var wireBody []byte
		var err error
		if countTokens {
			req, wireBody, err = svc.buildCountTokensRequest(context.Background(), c, account, body, "token", "oauth", "claude-haiku-4-5", mimic)
		} else {
			req, wireBody, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "token", "oauth", "claude-haiku-4-5", false, mimic)
		}
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		return req.Header, gjson.GetBytes(wireBody, "metadata.user_id").String()
	}
	requireIdentity := func(t *testing.T, want Fingerprint, h http.Header) {
		got := Fingerprint{
			UserAgent: getHeaderRaw(h, "User-Agent"), StainlessLang: getHeaderRaw(h, "X-Stainless-Lang"),
			StainlessPackageVersion: getHeaderRaw(h, "X-Stainless-Package-Version"), StainlessOS: getHeaderRaw(h, "X-Stainless-OS"),
			StainlessArch: getHeaderRaw(h, "X-Stainless-Arch"), StainlessRuntime: getHeaderRaw(h, "X-Stainless-Runtime"),
			StainlessRuntimeVersion: getHeaderRaw(h, "X-Stainless-Runtime-Version"),
		}
		require.Equal(t, want, got)
	}
	t.Run("claude code relayed by another client", func(t *testing.T) {
		resetGatewayForwardingSettingsCacheForTest(t)
		got, _ := send(t, &stubIdentityCache{}, headersWithUA("axios/1.7.2"), false, false)
		requireIdentity(t, defaultFingerprint(), got)
	})
	for _, countTokens := range []bool{false, true} {
		path := map[bool]string{false: "messages", true: "count_tokens"}[countTokens]
		for name, headers := range otherClients {
			// A Claude Code that is not newer than the defaults leaves them in place.
			for cli, want := range map[Fingerprint]Fingerprint{newer: newer, current: defaultFingerprint()} {
				t.Run(path+"/first request from "+name+", then "+cli.UserAgent, func(t *testing.T) {
					resetGatewayForwardingSettingsCacheForTest(t)
					cache := &stubIdentityCache{}
					for range 2 {
						send(t, cache, headers, countTokens, true)
						clientID := cache.fingerprint.ClientID
						got, userID := send(t, cache, sdkHeaders(cli.UserAgent, cli), countTokens, false)
						requireIdentity(t, want, got)
						require.Equal(t, clientID, gjson.Get(userID, "device_id").String())
					}
				})
			}
		}
		for name, fp := range stored {
			withoutSDKHeaders := defaultFingerprint()
			withoutSDKHeaders.UserAgent = newer.UserAgent
			for next, want := range map[string]Fingerprint{
				"a newer claude code": newer, "a current claude code": current, "one without sdk headers": withoutSDKHeaders,
			} {
				t.Run(path+"/stored from "+name+", then "+next, func(t *testing.T) {
					resetGatewayForwardingSettingsCacheForTest(t)
					fp.ClientID, fp.UpdatedAt = "client-1", time.Now().Unix()
					cache := &stubIdentityCache{fingerprint: &fp}
					headers := sdkHeaders(want.UserAgent, want)
					if want == withoutSDKHeaders {
						headers = headersWithUA(want.UserAgent)
					}
					got, userID := send(t, cache, headers, countTokens, false)
					requireIdentity(t, want, got)
					require.Equal(t, "client-1", gjson.Get(userID, "device_id").String())
				})
			}
		}
	}
}
