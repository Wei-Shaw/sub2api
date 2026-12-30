package service

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

type geminiGroundingSource struct {
	URL   string
	Title string
}

type geminiGroundingCitation struct {
	URL        string
	Title      string
	CitedText  string
	StartIndex int
	EndIndex   int
}

type geminiGroundingInfo struct {
	Queries   []string
	Sources   []geminiGroundingSource
	Citations []geminiGroundingCitation
}

type geminiGroundingAccumulator struct {
	raw map[string]any
}

func (a *geminiGroundingAccumulator) Observe(geminiResp map[string]any) {
	if a == nil {
		return
	}
	gm := extractRawGeminiGroundingMetadata(geminiResp)
	if len(gm) == 0 {
		return
	}
	a.raw = mergeRawGeminiGroundingMetadata(a.raw, gm)
}

func (a *geminiGroundingAccumulator) Raw() map[string]any {
	if a == nil {
		return nil
	}
	return a.raw
}

func (a *geminiGroundingAccumulator) Build() *geminiGroundingInfo {
	if a == nil || len(a.raw) == 0 {
		return nil
	}
	return parseGeminiGroundingMetadata(a.raw)
}

func extractRawGeminiGroundingMetadata(geminiResp map[string]any) map[string]any {
	if len(geminiResp) == 0 {
		return nil
	}
	candidates, ok := geminiResp["candidates"].([]any)
	if !ok || len(candidates) == 0 {
		return nil
	}
	cand, ok := candidates[0].(map[string]any)
	if !ok {
		return nil
	}
	gm, ok := cand["groundingMetadata"].(map[string]any)
	if !ok || len(gm) == 0 {
		return nil
	}
	return gm
}

func extractGeminiGroundingMetadata(geminiResp map[string]any) *geminiGroundingInfo {
	return parseGeminiGroundingMetadata(extractRawGeminiGroundingMetadata(geminiResp))
}

func mergeRawGeminiGroundingMetadata(dst, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	if srcQueries, ok := src["webSearchQueries"].([]any); ok && len(srcQueries) > 0 {
		seen := make(map[string]struct{})
		var merged []any
		if existing, ok := dst["webSearchQueries"].([]any); ok {
			for _, item := range existing {
				if q, ok := item.(string); ok {
					trimmed := strings.TrimSpace(q)
					if trimmed != "" {
						if _, dup := seen[trimmed]; !dup {
							seen[trimmed] = struct{}{}
							merged = append(merged, trimmed)
						}
					}
				}
			}
		}
		for _, item := range srcQueries {
			if q, ok := item.(string); ok {
				trimmed := strings.TrimSpace(q)
				if trimmed != "" {
					if _, dup := seen[trimmed]; !dup {
						seen[trimmed] = struct{}{}
						merged = append(merged, trimmed)
					}
				}
			}
		}
		if len(merged) > 0 {
			dst["webSearchQueries"] = merged
		}
	}
	for _, key := range []string{"groundingChunks", "groundingSupports"} {
		if items, ok := src[key].([]any); ok && len(items) > 0 {
			existing, _ := dst[key].([]any)
			dst[key] = appendGeminiGroundingItems(existing, items)
		}
	}
	return dst
}

// appendGeminiGroundingItems 合并两帧的列表。Gemini 每帧只带新增的来源，groundingChunkIndices 按各帧依次拼接后的
// 顺序编号（https://ai.google.dev/api/generate-content）；重发全量的上游，其中一份是另一份的开头，取长的。
func appendGeminiGroundingItems(existing, items []any) []any {
	shared := min(len(existing), len(items))
	if reflect.DeepEqual(existing[:shared], items[:shared]) {
		if len(items) > len(existing) {
			return items
		}
		return existing
	}
	return append(existing, items...)
}

func attachGeminiGroundingMetadata(response map[string]any, rawGrounding map[string]any) map[string]any {
	if len(rawGrounding) == 0 {
		return response
	}
	if response == nil {
		response = map[string]any{}
	}
	candidates, ok := response["candidates"].([]any)
	if !ok || len(candidates) == 0 {
		candidates = []any{map[string]any{}}
		response["candidates"] = candidates
	}
	cand, ok := candidates[0].(map[string]any)
	if !ok {
		cand = map[string]any{}
		candidates[0] = cand
	}
	// rawGrounding 已含各帧累计的内容，existing 只是其中一帧，不能再合并一次。
	existing, _ := cand["groundingMetadata"].(map[string]any)
	if existing == nil {
		existing = make(map[string]any, len(rawGrounding))
	}
	maps.Copy(existing, rawGrounding)
	cand["groundingMetadata"] = existing
	return response
}

func parseGeminiGroundingMetadata(gm map[string]any) *geminiGroundingInfo {
	if len(gm) == 0 {
		return nil
	}

	info := &geminiGroundingInfo{}

	// 1. Queries
	if rawQueries, ok := gm["webSearchQueries"].([]any); ok {
		seenQueries := make(map[string]struct{}, len(rawQueries))
		for _, item := range rawQueries {
			q, _ := item.(string)
			q = strings.TrimSpace(q)
			if q == "" {
				continue
			}
			if _, dup := seenQueries[q]; dup {
				continue
			}
			seenQueries[q] = struct{}{}
			info.Queries = append(info.Queries, q)
		}
	}

	// 2. Chunks (keep original index map for groundingSupports references)
	chunkByIdx := make(map[int]geminiGroundingSource)
	if rawChunks, ok := gm["groundingChunks"].([]any); ok {
		seenURLs := make(map[string]struct{}, len(rawChunks))
		for idx, item := range rawChunks {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			web, ok := cm["web"].(map[string]any)
			if !ok {
				continue
			}
			uri, _ := web["uri"].(string)
			uri = strings.TrimSpace(uri)
			if uri == "" {
				continue
			}
			title, _ := web["title"].(string)
			title = strings.TrimSpace(title)
			if title == "" {
				title = uri
			}
			src := geminiGroundingSource{URL: uri, Title: title}
			chunkByIdx[idx] = src
			if _, dup := seenURLs[uri]; dup {
				continue
			}
			seenURLs[uri] = struct{}{}
			info.Sources = append(info.Sources, src)
		}
	}

	// 3. Supports -> citations
	if rawSupports, ok := gm["groundingSupports"].([]any); ok && len(chunkByIdx) > 0 {
		type citationKey struct {
			url   string
			start int
			end   int
			text  string
		}
		seenCitations := make(map[citationKey]struct{})
		for _, item := range rawSupports {
			sm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			indices, ok := sm["groundingChunkIndices"].([]any)
			if !ok || len(indices) == 0 {
				continue
			}
			var segText string
			var startIdx, endIdx int
			if seg, ok := sm["segment"].(map[string]any); ok {
				segText, _ = seg["text"].(string)
				if v, ok := asInt(seg["startIndex"]); ok && v > 0 {
					startIdx = v
				}
				if v, ok := asInt(seg["endIndex"]); ok && v > 0 {
					endIdx = v
				}
			}
			for _, rawIdx := range indices {
				chunkIdx, ok := asInt(rawIdx)
				if !ok {
					continue
				}
				src, exists := chunkByIdx[chunkIdx]
				if !exists {
					continue
				}
				key := citationKey{url: src.URL, start: startIdx, end: endIdx, text: segText}
				if _, dup := seenCitations[key]; dup {
					continue
				}
				seenCitations[key] = struct{}{}
				info.Citations = append(info.Citations, geminiGroundingCitation{
					URL:        src.URL,
					Title:      src.Title,
					CitedText:  segText,
					StartIndex: startIdx,
					EndIndex:   endIdx,
				})
			}
		}
	}

	if len(info.Queries) == 0 && len(info.Sources) == 0 {
		return nil
	}
	return info
}

func (info *geminiGroundingInfo) effectiveCitations() []geminiGroundingCitation {
	if info == nil {
		return nil
	}
	if len(info.Citations) > 0 {
		return info.Citations
	}
	if len(info.Sources) == 0 {
		return nil
	}
	out := make([]geminiGroundingCitation, 0, len(info.Sources))
	for _, src := range info.Sources {
		out = append(out, geminiGroundingCitation{
			URL:   src.URL,
			Title: src.Title,
		})
	}
	return out
}

func geminiGroundingToAnthropicBlocks(info *geminiGroundingInfo) []map[string]any {
	if info == nil || (len(info.Queries) == 0 && len(info.Sources) == 0) {
		return nil
	}
	results := make([]map[string]any, 0, len(info.Sources))
	for _, src := range info.Sources {
		results = append(results, map[string]any{
			"type":  "web_search_result",
			"url":   src.URL,
			"title": src.Title,
		})
	}

	queries := info.Queries
	if len(queries) == 0 {
		queries = []string{""}
	}

	blocks := make([]map[string]any, 0, len(queries)*2)
	for i, q := range queries {
		toolUseID := "srvtoolu_" + randomHex(8)
		blocks = append(blocks, map[string]any{
			"type":  "server_tool_use",
			"id":    toolUseID,
			"name":  "web_search",
			"input": map[string]any{"query": q},
		})
		blockResults := []map[string]any{}
		if i == 0 {
			blockResults = results
		}
		blocks = append(blocks, map[string]any{
			"type":        "web_search_tool_result",
			"tool_use_id": toolUseID,
			"content":     blockResults,
		})
	}
	return blocks
}

func geminiGroundingToAnthropicCitations(info *geminiGroundingInfo) []map[string]any {
	citations := info.effectiveCitations()
	if len(citations) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(citations))
	for _, c := range citations {
		item := map[string]any{
			"type":       "web_search_result_location",
			"url":        c.URL,
			"title":      c.Title,
			"cited_text": c.CitedText,
		}
		out = append(out, item)
	}
	return out
}

type geminiResponsesWebSearchSource struct {
	Type  string `json:"type"`
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

func geminiGroundingToResponsesWebSearchItems(info *geminiGroundingInfo) []apicompat.ResponsesOutput {
	if info == nil || (len(info.Queries) == 0 && len(info.Sources) == 0) {
		return nil
	}
	action := &apicompat.WebSearchAction{
		Type: "search",
	}
	if len(info.Queries) > 0 {
		action.Query = info.Queries[0]
		action.Queries = append([]string(nil), info.Queries...)
	}
	if len(info.Sources) > 0 {
		sources := make([]geminiResponsesWebSearchSource, 0, len(info.Sources))
		for _, src := range info.Sources {
			sources = append(sources, geminiResponsesWebSearchSource{
				Type:  "url",
				URL:   src.URL,
				Title: src.Title,
			})
		}
		if rawSources, err := json.Marshal(sources); err == nil {
			action.Sources = rawSources
		}
	}
	return []apicompat.ResponsesOutput{{
		Type:   "web_search_call",
		ID:     "ws_" + randomHex(8),
		Status: "completed",
		Action: action,
	}}
}

func geminiGroundingToResponsesAnnotations(info *geminiGroundingInfo, fullText string) []apicompat.ResponsesAnnotation {
	citations := info.effectiveCitations()
	if len(citations) == 0 {
		return nil
	}
	out := make([]apicompat.ResponsesAnnotation, 0, len(citations))
	for _, c := range citations {
		startIdx := geminiByteOffsetToRuneOffset(fullText, c.StartIndex)
		endIdx := geminiByteOffsetToRuneOffset(fullText, c.EndIndex)
		if endIdx < startIdx {
			endIdx = startIdx
		}
		out = append(out, apicompat.ResponsesAnnotation{
			Type:       "url_citation",
			URL:        c.URL,
			Title:      c.Title,
			StartIndex: startIdx,
			EndIndex:   endIdx,
		})
	}
	return out
}

func geminiByteOffsetToRuneOffset(text string, byteOffset int) int {
	if byteOffset <= 0 || text == "" {
		return 0
	}
	if byteOffset >= len(text) {
		return utf8.RuneCountInString(text)
	}
	return utf8.RuneCountInString(text[:byteOffset])
}
