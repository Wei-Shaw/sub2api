package repository

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alibabacloud-go/tea/dara"
	"github.com/alibabacloud-go/tea/tea"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func clearAliyunCaptchaTestProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"HTTP_PROXY",
		"http_proxy",
		"HTTPS_PROXY",
		"https_proxy",
		"ALL_PROXY",
		"all_proxy",
	} {
		t.Setenv(key, "")
	}
}

// newAliyunCaptchaTestTarget 起一个假的阿里云端点，让真实 SDK 走完整的签名/序列化链路。
func newAliyunCaptchaTestTarget(t *testing.T, handler http.HandlerFunc) (*aliyunCaptchaVerifier, service.AliyunCaptchaCredentials) {
	t.Helper()
	clearAliyunCaptchaTestProxyEnv(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	verifier := &aliyunCaptchaVerifier{protocol: "HTTP", timeoutMillis: 2_000}
	cred := service.AliyunCaptchaCredentials{
		AccessKeyID:     "test-ak-id",
		AccessKeySecret: "test-ak-secret",
		SceneID:         "scene-1",
		Endpoint:        strings.TrimPrefix(server.URL, "http://"),
	}
	return verifier, cred
}

func TestAliyunCaptchaVerifier_VerifySuccess(t *testing.T) {
	var capturedParam, capturedSceneID string
	verifier, cred := newAliyunCaptchaTestTarget(t, func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		capturedParam = r.Form.Get("CaptchaVerifyParam")
		capturedSceneID = r.Form.Get("SceneId")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Code":"Success","Message":"success","RequestId":"req-1","Success":true,"Result":{"VerifyResult":true,"VerifyCode":"T001"}}`))
	})

	result, err := verifier.VerifyCaptcha(context.Background(), cred, "the-verify-param")
	require.NoError(t, err)
	require.True(t, result.VerifyResult)
	require.Equal(t, "T001", result.VerifyCode)
	require.Equal(t, "the-verify-param", capturedParam)
	require.Equal(t, "scene-1", capturedSceneID)
}

func TestAliyunCaptchaVerifier_VerifyResultFalse(t *testing.T) {
	verifier, cred := newAliyunCaptchaTestTarget(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Code":"Success","RequestId":"req-2","Success":true,"Result":{"VerifyResult":false,"VerifyCode":"F002"}}`))
	})

	result, err := verifier.VerifyCaptcha(context.Background(), cred, "bad-param")
	require.NoError(t, err)
	require.False(t, result.VerifyResult)
	require.Equal(t, "F002", result.VerifyCode)
}

func TestAliyunCaptchaVerifier_APIErrorNormalized(t *testing.T) {
	verifier, cred := newAliyunCaptchaTestTarget(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"Code":"SignatureDoesNotMatch","Message":"Specified signature is not matched with our calculation.","RequestId":"req-3"}`))
	})

	_, err := verifier.VerifyCaptcha(context.Background(), cred, "param")
	require.Error(t, err)
	var apiErr *service.AliyunCaptchaAPIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, "SignatureDoesNotMatch", apiErr.Code)
}

func TestAliyunCaptchaVerifier_TransportError(t *testing.T) {
	clearAliyunCaptchaTestProxyEnv(t)
	server := httptest.NewServer(http.NotFoundHandler())
	endpoint := strings.TrimPrefix(server.URL, "http://")
	server.Close() // 立即关闭，制造连接失败

	verifier := &aliyunCaptchaVerifier{protocol: "HTTP", timeoutMillis: 2_000}
	cred := service.AliyunCaptchaCredentials{
		AccessKeyID:     "test-ak-id",
		AccessKeySecret: "test-ak-secret",
		SceneID:         "scene-1",
		Endpoint:        endpoint,
	}

	_, err := verifier.VerifyCaptcha(context.Background(), cred, "param")
	require.Error(t, err)
	var apiErr *service.AliyunCaptchaAPIError
	require.False(t, errors.As(err, &apiErr), "transport errors must not be normalized to API errors")
}

func TestAliyunCaptchaVerifier_GatewayErrorWithoutCodeNotNormalized(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "http 502 empty body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
		},
		{
			name: "http 502 json body without code",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"Message":"bad gateway","RequestId":"req-502"}`))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verifier, cred := newAliyunCaptchaTestTarget(t, tc.handler)

			_, err := verifier.VerifyCaptcha(context.Background(), cred, "param")
			require.Error(t, err)

			var apiErr *service.AliyunCaptchaAPIError
			require.False(t, errors.As(err, &apiErr), "gateway error without OpenAPI code must not be normalized to API error")

			var daraErr *dara.SDKError
			var teaErr *tea.SDKError
			require.True(t, errors.As(err, &daraErr) || errors.As(err, &teaErr), "expected underlying SDK error to be preserved, got %T: %v", err, err)
		})
	}
}

func TestNormalizeAliyunCaptchaError(t *testing.T) {
	t.Run("non-API SDK errors returned unchanged", func(t *testing.T) {
		tests := []struct {
			name string
			err  error
		}{
			{
				name: "tea SDKError nil code",
				err:  &tea.SDKError{Code: nil, Message: tea.String("code: 502")},
			},
			{
				name: "tea SDKError empty code",
				err:  &tea.SDKError{Code: tea.String(""), Message: tea.String("code: 502")},
			},
			{
				name: "tea SDKError whitespace code",
				err:  &tea.SDKError{Code: tea.String(" \t\n "), Message: tea.String("code: 502")},
			},
			{
				name: "tea SDKError literal nil code",
				err:  &tea.SDKError{Code: tea.String("<nil>"), Message: tea.String("code: 502, <nil> request id: <nil>")},
			},
			{
				name: "dara SDKError nil code",
				err:  &dara.SDKError{Code: nil, Message: dara.String("code: 502")},
			},
			{
				name: "dara SDKError empty code",
				err:  &dara.SDKError{Code: dara.String(""), Message: dara.String("code: 502")},
			},
			{
				name: "dara SDKError whitespace code",
				err:  &dara.SDKError{Code: dara.String("   "), Message: dara.String("code: 502")},
			},
			{
				name: "dara SDKError literal nil code",
				err:  &dara.SDKError{Code: dara.String("<nil>"), Message: dara.String("code: 502, <nil> request id: <nil>")},
			},
			{
				name: "dara SDKError padded literal nil code",
				err:  &dara.SDKError{Code: dara.String(" <nil> "), Message: dara.String("code: 502")},
			},
			{
				name: "non-SDK transport error",
				err:  errors.New("dial tcp 127.0.0.1:12345: connect: connection refused"),
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := normalizeAliyunCaptchaError(tc.err)
				require.Same(t, tc.err, got)

				var apiErr *service.AliyunCaptchaAPIError
				require.False(t, errors.As(got, &apiErr))
			})
		}
	})

	t.Run("valid SDK business errors normalized", func(t *testing.T) {
		tests := []struct {
			name        string
			err         error
			wantCode    string
			wantMessage string
		}{
			{
				name: "tea SDKError valid business code",
				err: &tea.SDKError{
					Code:    tea.String("SignatureDoesNotMatch"),
					Message: tea.String("signature mismatch"),
				},
				wantCode:    "SignatureDoesNotMatch",
				wantMessage: "signature mismatch",
			},
			{
				name: "dara SDKError valid business code",
				err: &dara.SDKError{
					Code:    dara.String("InvalidAccessKeyId.NotFound"),
					Message: dara.String("access key not found"),
				},
				wantCode:    "InvalidAccessKeyId.NotFound",
				wantMessage: "access key not found",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := normalizeAliyunCaptchaError(tc.err)
				var apiErr *service.AliyunCaptchaAPIError
				require.ErrorAs(t, got, &apiErr)
				require.Equal(t, tc.wantCode, apiErr.Code)
				require.Equal(t, tc.wantMessage, apiErr.Message)
			})
		}
	})
}
