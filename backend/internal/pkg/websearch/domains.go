package websearch

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
)

func (r SearchRequest) limitsDomains() bool {
	return len(r.AllowedDomains)+len(r.BlockedDomains) > 0
}

// cutEntries cuts the first entries at sep: "/" leaves the host, "*" the path before a wildcard.
func cutEntries(entries []string, sep string, limit int) []string {
	var cut []string
	seen := map[string]bool{}
	for _, entry := range entries {
		entry, _, _ = strings.Cut(entry, sep)
		if entry = strings.TrimSuffix(entry, "/"); len(cut) < limit && !seen[entry] {
			seen[entry] = true
			cut = append(cut, entry)
		}
	}
	return cut
}

// blockedHosts leaves out the entries that block only a part of their host.
func (r SearchRequest) blockedHosts(limit int) []string {
	return cutEntries(slices.DeleteFunc(slices.Clone(r.BlockedDomains), func(entry string) bool {
		return strings.Contains(entry, "/")
	}), "/", limit)
}

// siteQuery adds as many site: operators as fit in what Google (32 words) and Brave (400 characters) read.
func (r SearchRequest) siteQuery(sep, not string) string {
	query, prefix := r.Query, " site:"
	fits := func(term string) bool {
		return len(query+term) <= 400 && len(strings.Fields(query+term)) <= 32
	}
	for _, entry := range cutEntries(r.AllowedDomains, sep, len(r.AllowedDomains)) {
		if term := prefix + entry; fits(term) {
			query, prefix = query+term, " OR site:"
		}
	}
	for _, host := range r.blockedHosts(len(r.BlockedDomains)) {
		if term := " " + not + "site:" + host; fits(term) {
			query += term
		}
	}
	return query
}

// filterResults applies the lists to the results: what was sent can be wider than they are, and a search engine may ignore site:.
func (r SearchRequest) filterResults(results []SearchResult) []SearchResult {
	if !r.limitsDomains() {
		return results
	}
	results = slices.DeleteFunc(results, func(result SearchResult) bool {
		u, err := url.Parse(result.URL)
		if err != nil || u.Hostname()+u.Path == "www.google.com/goto" {
			return true // a redirect does not tell where it leads
		}
		covers := func(entry string) bool { return entryCovers(entry, u) }
		return len(r.AllowedDomains) > 0 && !slices.ContainsFunc(r.AllowedDomains, covers) || slices.ContainsFunc(r.BlockedDomains, covers)
	})
	return results[:min(len(results), cmp.Or(max(r.MaxResults, 0), defaultMaxResults))]
}

// entryCovers: a host covers its subdomains, a path is a prefix and "*" in it stands for anything.
func entryCovers(entry string, u *url.URL) bool {
	host, path, _ := strings.Cut(entry, "/")
	if !strings.HasSuffix("."+strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), "."+host) {
		return false
	}
	rest := decodeSegments(strings.TrimPrefix(u.EscapedPath(), "/"))
	for i, part := range strings.Split(path, "*") {
		part = decodeSegments(part)
		at := strings.Index(rest, part)
		if at < 0 || i == 0 && at > 0 {
			return false
		}
		rest = rest[at+len(part):]
	}
	return true
}

// decodeSegments puts NUL between the segments, as an encoded slash is not a separator.
func decodeSegments(path string) string {
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		if decoded, err := url.PathUnescape(segment); err == nil {
			segments[i] = decoded
		}
	}
	return strings.Join(segments, "\x00")
}
