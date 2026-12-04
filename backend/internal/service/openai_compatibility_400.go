package service

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// Closed sets for replay after a compatibility 400. Adding a protocol field
// here also requires checking its value below. Function parameters support
// self-contained object schemas with scalar properties.
const (
	openAI400CommonFields    = "model stream temperature top_p tools tool_choice parallel_tool_calls store user"
	openAI400ResponsesFields = openAI400CommonFields + " input instructions max_output_tokens reasoning"
	openAI400ChatFields      = openAI400CommonFields + " messages max_tokens max_completion_tokens modalities audio" +
		" stream_options presence_penalty frequency_penalty stop seed reasoning_effort"

	openAI400ChatMessageFields      = "role content"
	openAI400ResponsesMessageFields = openAI400ChatMessageFields + " type"
	openAI400Roles                  = "user assistant system developer"
	openAI400TextFields             = "type text"
	openAI400ChatImageFields        = "type image_url"
	openAI400ResponsesImageFields   = openAI400ChatImageFields + " detail"
	openAI400ChatImageURLFields     = "url detail"
	openAI400Details                = "auto low high"
	openAI400AudioFields            = "voice format"
	openAI400Modalities             = "text audio"
	openAI400Voices                 = "alloy ash ballad coral echo fable nova onyx sage shimmer verse"
	openAI400AudioFormats           = "wav aac mp3 flac opus pcm16"
	openAI400ToolChoices            = "auto none required"
	openAI400ReasoningFields        = "effort summary"
	openAI400ReasoningEfforts       = "none minimal low medium high xhigh"
	openAI400ReasoningSummaries     = "auto concise detailed"
	openAI400StreamOptionsFields    = "include_usage"

	openAI400FunctionFields          = "name description parameters strict"
	openAI400ResponsesFunctionFields = openAI400FunctionFields + " type"
	openAI400FunctionWrapper         = "type function"
	openAI400ParametersFields        = "type properties required additionalProperties description"
	openAI400PropertyFields          = "type description enum"
	openAI400ScalarTypes             = "string number integer boolean"
	openAI400ResourceNames           = "id environment container file vector_store tunnel voice"
	openAI400ImageDataPattern        = `^(?i:data:image/(png|jpeg|webp|gif);base64),[A-Za-z0-9+/]+={0,2}$`
)

var openAI400ImageDataURL = regexp.MustCompile(openAI400ImageDataPattern)

func openAI400Member(value, allowed string) bool {
	for entry := range strings.FieldsSeq(allowed) {
		if entry == value {
			return true
		}
	}
	return false
}

func openAI400OnlyFields(object gjson.Result, allowed string) bool {
	if !object.IsObject() || hasDuplicateJSONObjectKeys(object) {
		return false
	}
	ok := true
	object.ForEach(func(key, _ gjson.Result) bool {
		ok = openAI400Member(key.Str, allowed)
		return ok
	})
	return ok
}

// Empty arrays of input, content or modalities cannot establish a replayable request.
func openAI400Every(array gjson.Result, allowEmpty bool, valid func(gjson.Result) bool) bool {
	if !array.IsArray() {
		return false
	}
	ok := allowEmpty
	array.ForEach(func(_, value gjson.Result) bool {
		ok = valid(value)
		return ok
	})
	return ok
}

func openAI400RequestCanReplay(body []byte, chat bool) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	req := parseRawJSONView(body)
	input, fields := req.Get("input"), openAI400ResponsesFields
	if chat {
		input, fields = req.Get("messages"), openAI400ChatFields
	}
	if !openAI400OnlyFields(req, fields) {
		return false
	}
	ok := true
	req.ForEach(func(key, val gjson.Result) bool {
		switch key.Str {
		case "input", "messages":
			ok = (!chat && val.Type == gjson.String && val.Str != "") || openAI400Every(val, false, func(item gjson.Result) bool {
				return openAI400Message(item, chat)
			})
		case "model":
			ok = val.Str != ""
		case "instructions":
			ok = val.Type == gjson.String
		case "stream", "store", "parallel_tool_calls":
			ok = val.IsBool()
		case "user":
			ok = val.Type == gjson.String
		case "tool_choice":
			ok = val.Type == gjson.String && openAI400Member(val.Str, openAI400ToolChoices)
		case "reasoning":
			effort, summary := val.Get("effort"), val.Get("summary")
			ok = openAI400OnlyFields(val, openAI400ReasoningFields) &&
				(!effort.Exists() || effort.Type == gjson.String && openAI400Member(effort.Str, openAI400ReasoningEfforts)) &&
				(!summary.Exists() || summary.Type == gjson.String && openAI400Member(summary.Str, openAI400ReasoningSummaries))
		case "reasoning_effort":
			ok = val.Type == gjson.String && openAI400Member(val.Str, openAI400ReasoningEfforts)
		case "stream_options":
			ok = req.Get("stream").Type == gjson.True && openAI400OnlyFields(val, openAI400StreamOptionsFields) &&
				val.Get("include_usage").IsBool()
		case "presence_penalty", "frequency_penalty":
			ok = val.Type == gjson.Number && val.Num >= -2 && val.Num <= 2
		case "stop":
			n := 0
			ok = val.Type == gjson.String || openAI400Every(val, false, func(v gjson.Result) bool {
				n++
				return n <= 4 && v.Type == gjson.String
			})
		case "seed":
			_, err := strconv.ParseInt(val.Raw, 10, 64)
			ok = val.Type == gjson.Number && err == nil
		case "temperature":
			ok = val.Type == gjson.Number && val.Num >= 0 && val.Num <= 2
		case "top_p":
			ok = val.Type == gjson.Number && val.Num >= 0 && val.Num <= 1
		case "max_output_tokens", "max_tokens", "max_completion_tokens":
			ok = val.Type == gjson.Number && val.Int() > 0 && !strings.ContainsAny(val.Raw, ".eE")
		case "tools":
			ok = openAI400Every(val, true, func(tool gjson.Result) bool { return openAI400Function(tool, chat) })
		case "modalities":
			ok = openAI400Every(val, false, func(modality gjson.Result) bool { return openAI400Member(modality.Str, openAI400Modalities) })
		case "audio":
			ok = openAI400OnlyFields(val, openAI400AudioFields) && openAI400Member(val.Get("voice").Str, openAI400Voices) &&
				openAI400Member(val.Get("format").Str, openAI400AudioFormats)
		default:
			ok = false
		}
		return ok
	})
	return ok && input.Exists()
}

func openAI400Message(item gjson.Result, chat bool) bool {
	fields := openAI400ChatMessageFields
	if !chat {
		fields = openAI400ResponsesMessageFields
		if typ := item.Get("type"); typ.Exists() && typ.Str != "message" {
			return false
		}
	}
	if !openAI400OnlyFields(item, fields) || !openAI400Member(item.Get("role").Str, openAI400Roles) {
		return false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return true
	}
	return openAI400Every(content, false, func(part gjson.Result) bool {
		switch part.Get("type").Str {
		case "input_text":
			return !chat && openAI400OnlyFields(part, openAI400TextFields) && part.Get("text").Type == gjson.String
		case "text":
			return chat && openAI400OnlyFields(part, openAI400TextFields) && part.Get("text").Type == gjson.String
		case "input_image":
			return !chat && openAI400OnlyFields(part, openAI400ResponsesImageFields) && openAI400InlineImage(part, "image_url")
		case "image_url":
			image := part.Get("image_url")
			return chat && openAI400OnlyFields(part, openAI400ChatImageFields) && openAI400OnlyFields(image, openAI400ChatImageURLFields) && openAI400InlineImage(image, "url")
		default:
			return false
		}
	})
}

func openAI400InlineImage(image gjson.Result, field string) bool {
	detail := image.Get("detail")
	url := image.Get(field).Str
	// Base64 must come in whole 4-character groups; the pattern already limits padding to the end.
	return (!detail.Exists() || openAI400Member(detail.Str, openAI400Details)) && openAI400ImageDataURL.MatchString(url) &&
		(len(url)-strings.IndexByte(url, ',')-1)%4 == 0
}

func openAI400Function(tool gjson.Result, chat bool) bool {
	if tool.Get("type").Str != "function" {
		return false
	}
	fields := openAI400ResponsesFunctionFields
	if chat {
		if !openAI400OnlyFields(tool, openAI400FunctionWrapper) {
			return false
		}
		tool, fields = tool.Get("function"), openAI400FunctionFields
	}
	if !openAI400OnlyFields(tool, fields) || tool.Get("name").Str == "" {
		return false
	}
	if desc := tool.Get("description"); desc.Exists() && desc.Type != gjson.String {
		return false
	}
	if strict := tool.Get("strict"); strict.Exists() && !strict.IsBool() {
		return false
	}
	params := tool.Get("parameters")
	return !params.Exists() || openAI400Parameters(params)
}

func openAI400Parameters(params gjson.Result) bool {
	if !openAI400OnlyFields(params, openAI400ParametersFields) || params.Get("type").Str != "object" {
		return false
	}
	if desc := params.Get("description"); desc.Exists() && desc.Type != gjson.String {
		return false
	}
	if additional := params.Get("additionalProperties"); additional.Exists() && !additional.IsBool() {
		return false
	}
	properties := params.Get("properties")
	if properties.Exists() && (!properties.IsObject() || hasDuplicateJSONObjectKeys(properties)) {
		return false
	}
	names := make(map[string]bool)
	valid := true
	properties.ForEach(func(name, prop gjson.Result) bool {
		typ := prop.Get("type").Str
		valid = name.Str != "" && !strings.HasSuffix(name.Str, "_id") && !openAI400Member(name.Str, openAI400ResourceNames) &&
			openAI400OnlyFields(prop, openAI400PropertyFields) && openAI400Member(typ, openAI400ScalarTypes)
		if desc := prop.Get("description"); desc.Exists() && desc.Type != gjson.String {
			valid = false
		}
		if enum := prop.Get("enum"); enum.Exists() {
			valid = valid && typ == "string" && openAI400Every(enum, false, func(v gjson.Result) bool { return v.Type == gjson.String })
		}
		names[name.Str] = true
		return valid
	})
	required := params.Get("required")
	return valid && (!required.Exists() || openAI400Every(required, true, func(v gjson.Result) bool { return names[v.Str] }))
}
