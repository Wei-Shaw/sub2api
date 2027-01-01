package service

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

var invalidResponsesFunctionNameChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// Only an ordinary replayed function_call can trigger this repair. A dotted
// name alone is not evidence of a namespace or of a matching flat tool.
func aliasOpenAIResponsesHistoryToolNames(c *gin.Context, account *Account, body []byte) ([]byte, bool, error) {
	if account == nil || (!account.IsOpenAIApiKey() && !account.IsOpenAIOAuthLike()) || openAIResponsesRequestPathSuffix(c) != "" {
		return body, false, nil
	}
	if !bytes.Contains(body, []byte(`"function_call"`)) && !JSONMayEscapePlainASCII(body) {
		return body, false, nil
	}
	root := parseRawJSONView(body)
	input := root.Get("input")
	if !input.IsArray() {
		return body, false, nil
	}
	aliases := make(map[string]string)
	input.ForEach(func(_, item gjson.Result) bool {
		if item.Get("type").Str == "function_call" {
			name := item.Get("name").Str
			if invalidResponsesFunctionNameChar.MatchString(name) && strings.TrimSpace(name) != "" && item.Get("namespace").Str == "" {
				aliases[name] = ""
			}
		}
		return true
	})
	if len(aliases) == 0 {
		return body, false, nil
	}

	targets, used := responsesHistoryNameFields(root, input, aliases)
	reverse := make(map[string]string, len(aliases))
	edits := make([]jsonSpanEdit, 0, len(targets))
	for _, field := range targets {
		name := field.Str
		alias := aliases[name]
		if alias == "" {
			alias = availableResponsesFunctionName(name, used)
			used[alias] = true
			aliases[name] = alias
			reverse[alias] = strings.Clone(name)
		}
		edit, ok := newJSONSpanEdit(field, strconv.Quote(alias))
		if !ok {
			return body, false, fmt.Errorf("locate Responses function name")
		}
		edits = append(edits, edit)
	}
	rebuilt, ok := applyJSONSpanEdits(body, edits)
	if !ok {
		return body, false, fmt.Errorf("rewrite Responses function names")
	}
	mergeCodexToolNameReverse(c, reverse)
	return rebuilt, true, nil
}

// Reserve literal names before allocating any aliases, including tools
// declared after the call. Patch only protocol fields, never arguments,
// result payloads, schema examples or native namespace children.
func responsesHistoryNameFields(root, input gjson.Result, aliases map[string]string) ([]gjson.Result, map[string]bool) {
	used := make(map[string]bool)
	var targets []gjson.Result
	collect := func(field gjson.Result, function bool) {
		if field.Str == "" {
			return
		}
		used[field.Str] = true
		if _, needsAlias := aliases[field.Str]; function && needsAlias {
			targets = append(targets, field)
		}
	}
	collectFunction := func(obj gjson.Result) {
		plain := obj.Get("namespace").Str == ""
		collect(obj.Get("name"), plain)
		collect(obj.Get("function.name"), plain)
	}
	collectTools := func(tools gjson.Result) {
		if !tools.IsArray() {
			return
		}
		tools.ForEach(func(_, tool gjson.Result) bool {
			if tool.Get("type").Str == "function" {
				collectFunction(tool)
			} else {
				collect(tool.Get("name"), false)
			}
			return true
		})
	}
	collectTools(root.Get("tools"))
	root.Get("functions").ForEach(func(_, f gjson.Result) bool {
		collect(f.Get("name"), true)
		return true
	})
	collect(root.Get("function_call.name"), true)
	choice := root.Get("tool_choice")
	switch choice.Get("type").Str {
	case "allowed_tools":
		collectTools(choice.Get("tools"))
	case "function":
		collectFunction(choice)
	}
	input.ForEach(func(_, item gjson.Result) bool {
		switch item.Get("type").Str {
		case "function_call":
			collectFunction(item)
		case "custom_tool_call":
			collect(item.Get("name"), false)
		case "additional_tools", "tool_search_output":
			collectTools(item.Get("tools"))
		}
		return true
	})

	return targets, used
}

// Keep a readable prefix and a stable suffix even if two original names
// differ only by punctuation. Leave room in 64 bytes for literal clashes.
func availableResponsesFunctionName(name string, used map[string]bool) string {
	prefix := invalidResponsesFunctionNameChar.ReplaceAllString(name[:min(32, len(name))], "_")
	sum := sha256.Sum256([]byte(name))
	base := fmt.Sprintf("%s__%x", prefix, sum[:8])
	alias := base
	for n := 1; used[alias]; n++ {
		alias = base + "_" + strconv.Itoa(n)
	}
	return alias
}
