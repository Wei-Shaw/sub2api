package service

import "github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"

// The apicompat converters decide whether to forward temperature/top_p from
// the client's model name, but the request is only renamed to the mapped
// upstream model afterwards (account model_mapping, default mapped model,
// upstream normalization). A client alias that maps onto a reasoning model
// (gpt-5 and later) would therefore still carry sampling parameters, which the
// upstream rejects with "Unsupported parameter: 'top_p'".
//
// These helpers re-run the check against the final upstream model. They only
// ever strip: a client reasoning model mapped onto a non-reasoning upstream
// keeps the converter's (already stripped) result, so nothing is re-added for
// families the generation check does not know about (o-series, etc.).

func stripOpenAICompatResponsesSamplingParamsForUpstreamModel(req *apicompat.ResponsesRequest) {
	if req == nil || !apicompat.IsReasoningModel(req.Model) {
		return
	}
	req.Temperature = nil
	req.TopP = nil
}

func stripOpenAICompatChatSamplingParamsForUpstreamModel(req *apicompat.ChatCompletionsRequest) {
	if req == nil || !apicompat.IsReasoningModel(req.Model) {
		return
	}
	req.Temperature = nil
	req.TopP = nil
}
