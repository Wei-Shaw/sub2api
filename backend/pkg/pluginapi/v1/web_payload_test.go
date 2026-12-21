package pluginv1

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestWebPayloadRoundTrip(t *testing.T) {
	payload, err := NewWebRequestPayload(&WebRequest{Method: "POST", Path: "/plugins/example/api/run", Headers: map[string][]string{"X-Test": {"yes"}}, Body: []byte("hello"), UserID: 7})
	require.NoError(t, err)
	require.Equal(t, "POST", payload.AsMap()["method"])

	responsePayload, err := structpb.NewStruct(map[string]any{"status_code": 201, "headers": map[string]any{"Content-Type": []any{"application/json"}, "Connection": []any{"close"}}, "body_base64": base64.StdEncoding.EncodeToString([]byte(`{"ok":true}`))})
	require.NoError(t, err)
	response, err := ParseWebResponsePayload(responsePayload)
	require.NoError(t, err)
	require.Equal(t, 201, response.StatusCode)
	require.Equal(t, []byte(`{"ok":true}`), response.Body)
	require.Equal(t, []string{"application/json"}, response.Headers["Content-Type"])
	require.NotContains(t, response.Headers, "Connection")
}
