package service

import (
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
)

// ccVersionInBillingRe matches the semver part of cc_version (X.Y.Z).
var ccVersionInBillingRe = regexp.MustCompile(`cc_version=\d+\.\d+\.\d+`)

var ccVersionWithFingerprintInBillingRe = regexp.MustCompile(`cc_version=\d+\.\d+\.\d+\.[0-9a-fA-F]{3}\b`)

var ccThirdPartyEntrypointInBillingRe = regexp.MustCompile(`(?i)\bcc_entrypoint=claude-(?:[a-z0-9]+-)+3p([;\s]|$)`)

// effectiveBillingUserAgent 选择写进 x-anthropic-billing-header 的 User-Agent。
// OAuth mimicry 强制使用调用方传入的 mimicUserAgent（与出站 User-Agent 头同源、
// 同一次请求内取一次复用，保证 cc_version 与出站头版本严格一致），
// 其余情况使用账号指纹 UA。
func effectiveBillingUserAgent(mimicUserAgent, tokenType string, mimicClaudeCode bool, fingerprint *Fingerprint) string {
	if tokenType == "oauth" && mimicClaudeCode {
		return mimicUserAgent
	}
	if fingerprint == nil {
		return ""
	}
	return fingerprint.UserAgent
}

// syncOAuthBillingHeader aligns x-anthropic-billing-header in system blocks
// with the effective outbound User-Agent and normalizes third-party
// cc_entrypoint markers to cli on OAuth requests in a single pass.
func syncOAuthBillingHeader(body []byte, mimicUserAgent, tokenType string, mimicClaudeCode bool, fingerprint *Fingerprint, clientUA string) []byte {
	billingUA := effectiveBillingUserAgent(mimicUserAgent, tokenType, mimicClaudeCode, fingerprint)
	if billingUA == "" && tokenType == "oauth" && hasClaudeCLIThirdPartyMarker(clientUA) {
		if sanitized, usedFallback := sanitizeClaudeOAuthUserAgentWithFallback(clientUA, mimicUserAgent); usedFallback {
			billingUA = sanitized
		}
	}
	return rewriteBillingHeaderBlocks(body, ExtractCLIVersion(billingUA), tokenType == "oauth")
}

// syncBillingHeaderVersion rewrites cc_version in x-anthropic-billing-header
// system text blocks to match the version extracted from userAgent.
// Recompute any recognized fingerprint suffix because its input includes the version.
// Only touches system array blocks whose text starts with "x-anthropic-billing-header".
func syncBillingHeaderVersion(body []byte, userAgent string) []byte {
	return rewriteBillingHeaderBlocks(body, ExtractCLIVersion(userAgent), false)
}

func rewriteBillingHeaderBlocks(body []byte, version string, sanitizeThirdPartyEntrypoint bool) []byte {
	if len(body) == 0 || (version == "" && !sanitizeThirdPartyEntrypoint) {
		return body
	}

	systemResult := parseRawJSONView(body).Get("system")
	if !systemResult.IsArray() {
		return body
	}

	replacement := ""
	if version != "" {
		replacement = "cc_version=" + version
	}
	// The fingerprint depends only on the original messages and version, so it
	// is the same for every billing block. Compute it lazily, at most once.
	fingerprintedReplacement := ""
	var edits []jsonSpanEdit
	systemResult.ForEach(func(_, item gjson.Result) bool {
		text := item.Get("text")
		if !text.Exists() || text.Type != gjson.String {
			return true
		}
		rawText := text.String()
		if !strings.HasPrefix(rawText, "x-anthropic-billing-header") {
			return true
		}
		newText := rawText
		if version != "" {
			if fingerprintedReplacement == "" {
				fingerprintedReplacement = replacement + "." + computeClaudeCodeFingerprint(body, version)
			}
			newText = ccVersionWithFingerprintInBillingRe.ReplaceAllString(newText, fingerprintedReplacement)
			newText = ccVersionInBillingRe.ReplaceAllString(newText, replacement)
		}
		if sanitizeThirdPartyEntrypoint {
			newText = ccThirdPartyEntrypointInBillingRe.ReplaceAllString(newText, "cc_entrypoint=cli$1")
		}
		if newText != rawText {
			if edit, ok := newJSONSpanEdit(text, string(appendSJSONString(nil, newText))); ok {
				edits = append(edits, edit)
			}
		}
		return true
	})
	if out, ok := applyJSONSpanEdits(body, edits); ok {
		return out
	}
	return body
}
