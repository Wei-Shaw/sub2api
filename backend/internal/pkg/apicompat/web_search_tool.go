package apicompat

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// WebSearchFilters limits the Responses web_search tool to domains or keeps it off them.
type WebSearchFilters struct {
	AllowedDomains []string `json:"allowed_domains,omitempty"`
	BlockedDomains []string `json:"blocked_domains,omitempty"`
}

// BareDomains cuts the scheme and the path of every entry and is nil if no entry is left.
func (f *WebSearchFilters) BareDomains() *WebSearchFilters {
	if f == nil {
		return nil
	}
	return responsesWebSearchTool(bareDomains(f.AllowedDomains), bareDomains(f.BlockedDomains), nil).Filters
}

func responsesWebSearchTool(allowed, blocked []string, location json.RawMessage) ResponsesTool {
	tool := ResponsesTool{Type: "web_search", UserLocation: webSearchLocation(location)}
	if len(allowed)+len(blocked) > 0 {
		tool.Filters = &WebSearchFilters{AllowedDomains: allowed, BlockedDomains: blocked}
	}
	return tool
}

func anthropicWebSearchTool(t ResponsesTool) AnthropicTool {
	tool := AnthropicTool{Type: "web_search_20250305", Name: "web_search", UserLocation: webSearchLocation(t.UserLocation)}
	if t.Filters != nil {
		tool.AllowedDomains = t.Filters.AllowedDomains
		tool.BlockedDomains = overlappingBlockedDomains(t.Filters.AllowedDomains, t.Filters.BlockedDomains)
	}
	return tool
}

// overlappingBlockedDomains drops the blocked domains unrelated to the allowed ones: Anthropic takes only one list per tool.
func overlappingBlockedDomains(allowed, blocked []string) []string {
	hosts, above := map[string]bool{}, map[string]bool{}
	for _, host := range bareDomains(allowed) {
		hosts[host] = true
		for ok := true; ok; _, host, ok = strings.Cut(host, ".") {
			above[host] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(blocked), func(entry string) bool {
		related := len(hosts) == 0
		for _, host := range bareDomains([]string{entry}) {
			related = related || above[host]
			for ok := true; ok; _, host, ok = strings.Cut(host, ".") {
				related = related || hosts[host]
			}
		}
		return !related
	})
}

func bareDomains(entries []string) []string {
	var domains []string
	seen := map[string]bool{"": true}
	for _, entry := range entries {
		domain := strings.ToLower(strings.TrimSpace(entry))
		domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
		domain, _, _ = strings.Cut(domain, "/")
		if domain = strings.Trim(domain, "*."); !seen[domain] {
			seen[domain] = true
			domains = append(domains, domain)
		}
	}
	return domains
}

// webSearchLocation returns nil for a location without a place, which Chat Completions nests in "approximate".
func webSearchLocation(raw json.RawMessage) json.RawMessage {
	var location map[string]any
	if json.Unmarshal(raw, &location) != nil {
		return nil
	}
	if nested, ok := location["approximate"].(map[string]any); ok {
		location = nested
	}
	maps.DeleteFunc(location, func(key string, value any) bool { return key == "type" || value == nil || value == "" })
	if len(location) == 0 {
		return nil
	}
	location["type"] = "approximate"
	encoded, _ := json.Marshal(location)
	return encoded
}

// addChatWebSearch applies web_search_options to the web_search tool, which it adds if there is none.
func addChatWebSearch(tools []ResponsesTool, options json.RawMessage) []ResponsesTool {
	var parsed map[string]json.RawMessage
	_ = json.Unmarshal(options, &parsed)
	location := webSearchLocation(parsed["user_location"])
	for i := range tools {
		if tools[i].Type == "web_search" {
			if tools[i].UserLocation == nil {
				tools[i].UserLocation = location
			}
			return tools
		}
	}
	return append(tools, ResponsesTool{Type: "web_search", UserLocation: location})
}
