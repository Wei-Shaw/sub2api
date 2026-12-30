package typesafe

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateSystemOneRequestValidQuestionTypes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		wantModel string
	}{
		{"noul string state", `{"model":"jev-latest","state":"sample","questions":{"safety":{"type":"noul","instructions":"Evaluate safety","criteria":{"safe":"No harm"}}}}`, JevLatestModel},
		{"choice object state", `{"model":"jev-latest","state":{"text":"sample"},"questions":{"label":{"type":"choice","instructions":{"task":"Classify"},"criteria":{"safe":"Allowed","unsafe":null}}}}`, JevLatestModel},
		{"score array state", `{"model":"jev-latest","state":["sample"],"questions":{"quality":{"type":"score","instructions":["Rate quality"],"criteria":["poor","good"]}}}`, JevLatestModel},
		{"noul omitted instructions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul"}}}`, JevLatestModel},
		{"noul nullable instructions and criteria", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","instructions":null,"criteria":null}}}`, JevLatestModel},
		{"noul structured descriptions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","criteria":{"true":{"examples":["yes",null]},"false":["no",null],"extension":42}}}}`, JevLatestModel},
		{"choice structured descriptions", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"choice","instructions":null,"criteria":{"a":{"description":"A","extra":null},"b":["B",null],"c":null}}}}`, JevLatestModel},
		{"choice one criterion", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"choice","criteria":{"only":null}}}}`, JevLatestModel},
		{"score one level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","criteria":["only"]}}}`, JevLatestModel},
		{"score object level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","instructions":null,"criteria":[{"description":"only","extra":null}]}}}`, JevLatestModel},
		{"score array level", `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"score","criteria":[["only",null]]}}}`, JevLatestModel},
		{"nested extensions preserved", `{"model":"jev-latest","state":{"extension":[1,null]},"questions":{"q":{"type":"noul","extension":{"kept":true}}}}`, JevLatestModel},
		{"arbitrary versioned jev model", `{"model":"jev-1.16.0","state":"sample","questions":{"q":{"type":"noul","instructions":"Evaluate"}}}`, "jev-1.16.0"},
		{"arbitrary non jev model", `{"model":"clef-2","state":"sample","questions":{"q":{"type":"noul","instructions":"Evaluate"}}}`, "clef-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, err := ValidateSystemOneRequest([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, tc.wantModel, model)
		})
	}
}

func TestValidateSystemOneRequestRejectsInvalidRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"invalid json", `{`, "invalid JSON"},
		{"missing model", `{"state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`, "model"},
		{"model with whitespace", `{"model":" jev-latest ","state":"x","questions":{"q":{"type":"noul","instructions":"x"}}}`, "model must not contain leading or trailing whitespace"},
		{"missing state", `{"model":"jev-latest","questions":{"q":{"type":"noul","instructions":"x"}}}`, "state"},
		{"scalar state", `{"model":"jev-latest","state":42,"questions":{"q":{"type":"noul","instructions":"x"}}}`, "state"},
		{"empty questions", `{"model":"jev-latest","state":"x","questions":{}}`, "questions"},
		{"array questions", `{"model":"jev-latest","state":"x","questions":[{"type":"noul"}]}`, "questions must be a non-empty object"},
		{"null questions", `{"model":"jev-latest","state":"x","questions":null}`, "questions must be a non-empty object"},
		{"unknown question type", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"boolean","instructions":"x"}}}`, "unsupported type"},
		{"question type with whitespace", `{"model":"jev-latest","state":"x","questions":{"q":{"type":" noul ","instructions":"x"}}}`, "unsupported type"},
		{"noul criteria array", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"x","criteria":[]}}}`, "noul criteria"},
		{"noul numeric description", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","criteria":{"true":1}}}}`, "noul criteria"},
		{"noul boolean description", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","criteria":{"false":false}}}}`, "noul criteria"},
		{"missing choice criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice"}}}`, "choice criteria"},
		{"empty choice criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":{}}}}`, "choice criteria"},
		{"null choice criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":null}}}`, "choice criteria"},
		{"choice criteria array", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","criteria":[]}}}`, "choice criteria"},
		{"choice numeric value", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","instructions":"x","criteria":{"one":1}}}}`, "choice criteria"},
		{"missing score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score"}}}`, "score criteria"},
		{"empty score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":[]}}}`, "score criteria"},
		{"null score criteria", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":null}}}`, "score criteria"},
		{"score map is not wire protocol", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":{"0":"low"}}}}`, "score criteria"},
		{"numeric score level", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":["low",2]}}}`, "score criteria"},
		{"null score level", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","criteria":[null]}}}`, "score criteria"},
		{"numeric instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":1}}}`, "instructions"},
		{"boolean instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"choice","instructions":true,"criteria":{}}}}`, "instructions"},
		{"stream true", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"x"}},"stream":true}`, "streaming"},
		{"unknown top level", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}},"extension":[1,null]}`, "unknown top-level field"},
		{"case variant model smuggles upstream model", `{"model":"jev-pro","MODEL":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `must be written as "model"`},
		{"case variant stream hides streaming", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}},"stream":true,"Stream":false}`, `must be written as "stream"`},
		{"unicode fold variant state", `{"model":"jev-latest","state":"x","ſtate":"y","questions":{"q":{"type":"noul"}}}`, `must be written as "state"`},
		{"duplicate model", `{"model":"jev-pro","model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `duplicate field "model"`},
		{"escaped duplicate model", `{"\u006dodel":"jev-pro","model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`, `duplicate field "model"`},
		{"duplicate state", `{"model":"jev-latest","state":"benign","state":"payload","questions":{"q":{"type":"noul"}}}`, `duplicate field "state"`},
		{"duplicate question id", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"},"q":{"type":"noul"}}}`, `duplicate field "q"`},
		{"duplicate question instructions", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","instructions":"a","instructions":"b"}}}`, `duplicate field "instructions"`},
		{"case variant question type", `{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul","Type":"choice"}}}`, `must be written as "type"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateSystemOneRequest([]byte(tc.body))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			if tc.name == "stream true" {
				require.True(t, errors.Is(err, ErrStreamingUnsupported))
			}
		})
	}
}

func TestSystemOneContentLimits(t *testing.T) {
	for _, n := range []int{64, 65} {
		nested := strings.Repeat("[", n) + `"[1e400]"` + strings.Repeat("]", n)
		for _, field := range []string{"state", "instructions", "criteria"} {
			body := `{"model":"jev-latest","state":"x","questions":{"q":{"type":"score","instructions":"y","criteria":["ok"]}}}`
			body = strings.Replace(body, map[string]string{"state": `"x"`, "instructions": `"y"`, "criteria": `["ok"]`}[field], nested, 1)
			_, err := ValidateSystemOneRequest([]byte(body))
			if n == 64 {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "nesting")
			}
		}
	}
	for _, tc := range []struct {
		kind string
		max  int
	}{{"choice", 255}, {"score", 10}} {
		for _, size := range []int{tc.max, tc.max + 1} {
			var criteria any = make([]string, size)
			if tc.kind == "choice" {
				choices := make(map[string]any)
				for n := range size {
					choices[fmt.Sprint(n)] = nil
				}
				criteria = choices
			}
			raw, err := json.Marshal(criteria)
			require.NoError(t, err)
			doc := `{"model":"jev-latest","state":"x","questions":{"q":{"type":"` + tc.kind + `","criteria":` + string(raw) + `}}}`
			_, err = ValidateSystemOneRequest([]byte(doc))
			if size == tc.max {
				require.NoError(t, err)
			} else {
				var validation *ValidationError
				require.ErrorAs(t, err, &validation)
				require.Equal(t, []string{"body", "questions", "q", "criteria"}, validation.Location)
			}
		}
	}
}

func TestSystemOneValidationErrorDoesNotEchoUpstreamInput(t *testing.T) {
	req := []byte(`{"questions":{"q":{"type":"score"}}}`)
	raw := []byte(`{"detail":[{"loc":["body","questions","q","score","criteria"],"msg":"secret","type":"missing","input":"secret","ctx":{"value":"secret"}}]}`)
	safe := UpstreamValidationError(raw, req)
	require.Equal(t, []string{"body", "questions", "q", "score", "criteria"}, safe.Location)
	require.Equal(t, "missing", safe.Type)
	result, err := json.Marshal(safe)
	require.NoError(t, err)
	require.NotContains(t, string(result), "secret")
	for _, unsafe := range []string{`not json`, `{"detail":[{"loc":["body","questions","secret"]}]}`, `{"detail":[{"loc":["body","secret"]}]}`} {
		require.NotContains(t, UpstreamValidationError([]byte(unsafe), req).Error(), "secret")
	}
}

func TestDecodeSystemOneResponseToleratesUsageShapes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		model         string
		input, output int
	}{
		{"integers", `{"model":"jev-1","usage":{"input_tokens":12,"output_tokens":3}}`, "jev-1", 12, 3},
		{"floats", `{"model":"jev-1","usage":{"input_tokens":12.0,"output_tokens":2.6}}`, "jev-1", 12, 3},
		{"numeric strings", `{"usage":{"input_tokens":"15","output_tokens":" 4 "}}`, "", 15, 4},
		{"non numeric usage", `{"model":7,"usage":{"input_tokens":"many","output_tokens":null}}`, "", 0, 0},
		{"negative usage", `{"usage":{"input_tokens":-5}}`, "", 0, 0},
		{"usage not object", `{"model":"jev-1","usage":"none","answers":{}}`, "jev-1", 0, 0},
		{"missing usage", `{"answers":{}}`, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := DecodeSystemOneResponse(strings.NewReader(tc.body))
			require.NoError(t, err)
			require.Equal(t, []byte(tc.body), decoded.Body)
			require.Equal(t, tc.model, decoded.Model)
			require.Equal(t, tc.input, decoded.Usage.InputTokens)
			require.Equal(t, tc.output, decoded.Usage.OutputTokens)
		})
	}
}

func TestDecodeSystemOneResponseRejectsNonObjects(t *testing.T) {
	for _, body := range []string{`[]`, `"text"`, `null`, `{`, `data: {}`} {
		_, err := DecodeSystemOneResponse(strings.NewReader(body))
		require.Error(t, err, body)
	}
	_, err := DecodeSystemOneResponse(strings.NewReader(`{"pad":"` + strings.Repeat("a", MaxSystemOneResponseBytes) + `"}`))
	require.ErrorIs(t, err, ErrSystemOneResponseTooLarge)
}
