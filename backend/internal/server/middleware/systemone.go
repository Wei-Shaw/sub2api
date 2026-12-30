package middleware

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// PrepareSystemOne runs after authentication but before allowlisting, duplicate
// checks and composite routing. All three must see the same JSON as the handler.
func PrepareSystemOne(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.FullPath() != typesafe.SystemOnePath {
			c.Next()
			return
		}
		const component = "middleware.systemone"
		req := c.Request
		// Locally rejected requests also need a correlation ID. A real
		// upstream request ID takes precedence once a response is received.
		if id, ok := req.Context().Value(ctxkey.ClientRequestID).(string); ok && id != "" {
			c.Header(typesafe.RequestIDHeader, id)
		}
		enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
		if len(req.Header.Values("Content-Encoding")) > 1 ||
			(enc != "" && enc != "identity" && enc != "gzip" && enc != "x-gzip" && enc != "zstd") {
			c.AbortWithStatusJSON(http.StatusUnsupportedMediaType, typesafe.BadRequest("Expected a single gzip or zstd encoding"))
			return
		}
		body, err := httputil.ReadRequestBodyWithPrealloc(req)
		if err == nil && int64(len(body)) > limit {
			err = &http.MaxBytesError{Limit: limit}
		}
		if err != nil {
			if !RejectRequestBodyReadError(c, component, err) {
				AbortWithRequestBodyReadFailure(c, component, err)
			}
			return
		}
		contentType := req.Header.Get("Content-Type")
		media, _, _ := strings.Cut(contentType, ";")
		if strings.EqualFold(strings.TrimSpace(media), "multipart/form-data") {
			var upload *typesafe.SystemOneMultipart
			body, upload, err = typesafe.ParseSystemOneMultipart(req.Context(), contentType, body)
			if err != nil {
				var tooLarge *http.MaxBytesError
				if RejectRequestBodyReadError(c, component, err) {
					return
				}
				if errors.As(err, &tooLarge) {
					AbortWithRequestBodyReadFailure(c, component, err)
					return
				}
				writeGatewayInvalidRequest(c, http.StatusBadRequest, err.Error())
				c.Abort()
				return
			}
			service.SetSystemOneMultipart(c, upload)
			defer service.SetSystemOneMultipart(c, nil)
			req.Header.Set("Content-Type", "application/json")
		}
		// Check the JSON part before other protocols' lenient BOM handling.
		if !utf8.Valid(body) || !json.Valid(body) {
			c.AbortWithStatusJSON(http.StatusBadRequest, typesafe.BadRequest("Expected UTF-8 JSON without a byte order mark"))
			return
		}
		if req.URL.RawQuery != "" {
			body, err = systemOneQueryModel(req.URL.RawQuery, body)
			if err != nil {
				writeGatewayInvalidRequest(c, http.StatusBadRequest, err.Error())
				c.Abort()
				return
			}
		}
		requestmodel.ResetRequestBody(req, body)
		c.Next()
	}
}

// The official API accepts model in the query, the body, or both if identical.
// Resolve it once before model aliases are rewritten. Outbound requests use
// only the mapped body model.
func systemOneQueryModel(rawQuery string, body []byte) ([]byte, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, errors.New("invalid System One query")
	}
	models, ok := query["model"]
	if !ok {
		return body, nil
	}
	if len(models) != 1 || models[0] == "" || strings.TrimSpace(models[0]) != models[0] {
		return nil, errors.New("expected one non-empty model query parameter")
	}
	if !json.Valid(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, errors.New("invalid System One request JSON")
	}
	if model := gjson.GetBytes(body, "model"); model.Exists() {
		if model.Type != gjson.String || model.String() != models[0] {
			return nil, errors.New("query and body model must match")
		}
		return body, nil
	}
	return sjson.SetBytes(body, "model", models[0])
}
