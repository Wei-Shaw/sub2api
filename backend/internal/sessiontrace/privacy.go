package sessiontrace

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

const masked = "[REDACTED]"

var (
	normalizeKey = strings.NewReplacer("_", "", "-", "", ".", "")
	keyPattern   = regexp.MustCompile(`(?i)(?:\b(?:sk|rk|pk|bpv1)[-_][a-z0-9_-]{12,}|\b(?:bearer|basic)\s+[a-z0-9._~+/=-]{6,}|\beyJ[\w-]+\.eyJ[\w-]+\.[\w-]+)`)
	fieldPattern = regexp.MustCompile(`(?i)("(?:(?:proxy[-_])?authorization|auth|(?:x[-_])?(?:goog[-_])?api[-_]?key|(?:(?:x[-_]auth|access|refresh|auth|id|session)[-_]?)?token|password|(?:client[-_]?)?secret|cookie|private[-_]?key|credentials?)"\s*:\s*)"(?:[^"\\]|\\.)*"`)
)

func sensitive(name string) bool {
	key := strings.ToLower(normalizeKey.Replace(name))
	switch key {
	case "key", "code", "auth", "xauth", "xkey", "sig", "credential", "credentials", "apikey", "secwebsocketprotocol", "proxyauthenticate", "wwwauthenticate":
		return true
	}
	for _, part := range []string{"authorization", "cookie", "token", "apikey", "secret", "password", "signature", "privatekey", "securitykey"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

// Use request-local placeholders: an administrator can see a credential changed
// across attempts without exposing either its value or a persistent fingerprint.
type scrubber struct{ values []string }

func (s *scrubber) remember(value string) string {
	if value == "" {
		return masked
	}
	for i, v := range s.values {
		if value == v {
			return fmt.Sprintf("[REDACTED #%d]", i+1)
		}
	}
	if len(s.values) >= 64 || len(value) > 16384 {
		return masked
	}
	s.values = append(s.values, value)
	return fmt.Sprintf("[REDACTED #%d]", len(s.values))
}

func (s *scrubber) headers(h http.Header) http.Header {
	out := make(http.Header, len(h))
	for name, values := range h {
		for _, v := range values {
			if sensitive(name) {
				label := s.remember(v)
				if scheme, raw, ok := strings.Cut(v, " "); ok && (strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic")) {
					s.remember(strings.TrimSpace(raw))
					label = scheme + " " + label
				}
				if strings.Contains(strings.ToLower(name), "cookie") {
					for _, p := range strings.Split(v, ";") {
						if _, v, found := strings.Cut(p, "="); found {
							s.remember(strings.TrimSpace(v))
						}
					}
				}
				out.Add(name, label)
			} else {
				out.Add(name, clip(v, 16384))
			}
		}
	}
	return out
}

func (s *scrubber) url(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[invalid URL]"
	}
	u.User = nil
	u.Fragment = ""
	q := u.Query()
	for k, vs := range q {
		if sensitive(k) {
			for _, v := range vs {
				s.remember(v)
			}
			q.Set(k, masked)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *scrubber) replacer() *strings.Replacer {
	pairs := make([]string, 0, len(s.values)*2)
	for _, v := range s.values {
		if len(v) >= 6 {
			pairs = append(pairs, v, masked)
		}
	}
	return strings.NewReplacer(pairs...)
}

func cleanText(r *strings.Replacer, raw string) string {
	if raw == "" {
		return ""
	}
	v := r.Replace(raw)
	v = keyPattern.ReplaceAllString(v, masked)
	return fieldPattern.ReplaceAllString(v, `${1}"[REDACTED]"`)
}

func cleanHeaders(r *strings.Replacer, h http.Header) {
	for k, vs := range h {
		if !sensitive(k) {
			for i, v := range vs {
				vs[i] = cleanText(r, v)
			}
		}
	}
}

func clip(v string, n int) string {
	if len(v) > n {
		for n > 0 && !utf8.RuneStart(v[n]) {
			n--
		}
		v = v[:n]
	}
	return strings.Clone(strings.ReplaceAll(strings.ToValidUTF8(v, "�"), "\x00", ""))
}

func scopedID(identity Identity, client, label string) string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%d/%s/%s", identity.UserID, identity.KeyID, identity.GroupID, client, label)))
	return hex.EncodeToString(hash[:16])
}

func first(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func get(v gjson.Result, paths ...string) string {
	for _, p := range paths {
		if r := v.Get(p); r.Exists() && r.Type != gjson.Null && r.String() != "" {
			return r.String()
		}
	}
	return ""
}
