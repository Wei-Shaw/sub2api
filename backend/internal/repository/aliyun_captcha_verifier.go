package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	captcha "github.com/alibabacloud-go/captcha-20230305/client"
	openapiutil "github.com/alibabacloud-go/darabonba-openapi/v2/utils"
	"github.com/alibabacloud-go/tea/dara"
	"github.com/alibabacloud-go/tea/tea"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const aliyunCaptchaTimeoutMillis = 10_000

type aliyunCaptchaVerifier struct {
	protocol      string // "HTTPS"；测试注入 "HTTP" 指向 httptest.Server
	timeoutMillis int
}

func NewAliyunCaptchaVerifier() service.AliyunCaptchaVerifier {
	return &aliyunCaptchaVerifier{
		protocol:      "HTTPS",
		timeoutMillis: aliyunCaptchaTimeoutMillis,
	}
}

// VerifyCaptcha 调用阿里云验证码 2.0 VerifyIntelligentCaptcha。
// AK/SK 是可热更的后台设置，每次调用按当前凭证新建 client。
func (v *aliyunCaptchaVerifier) VerifyCaptcha(ctx context.Context, cred service.AliyunCaptchaCredentials, captchaVerifyParam string) (*service.AliyunCaptchaVerifyResult, error) {
	client, err := captcha.NewClient(&openapiutil.Config{
		AccessKeyId:     dara.String(cred.AccessKeyID),
		AccessKeySecret: dara.String(cred.AccessKeySecret),
		Endpoint:        dara.String(cred.Endpoint),
		Protocol:        dara.String(v.protocol),
		ConnectTimeout:  dara.Int(v.timeoutMillis),
		ReadTimeout:     dara.Int(v.timeoutMillis),
	})
	if err != nil {
		return nil, fmt.Errorf("create aliyun captcha client: %w", err)
	}

	request := &captcha.VerifyIntelligentCaptchaRequest{
		CaptchaVerifyParam: dara.String(captchaVerifyParam),
		SceneId:            dara.String(cred.SceneID),
	}

	response, err := client.VerifyIntelligentCaptchaWithContext(ctx, request, &dara.RuntimeOptions{})
	if err != nil {
		return nil, normalizeAliyunCaptchaError(err)
	}

	result := &service.AliyunCaptchaVerifyResult{}
	if body := response.Body; body != nil && body.Result != nil {
		result.VerifyResult = dara.BoolValue(body.Result.VerifyResult)
		result.VerifyCode = dara.StringValue(body.Result.VerifyCode)
	}
	return result, nil
}

// normalizeAliyunCaptchaError 仅将带有真实 OpenAPI 业务错误码的 SDK 错误归一化为
// service.AliyunCaptchaAPIError；缺少有效错误码（如网关/代理 502 空响应体）以及
// 其余传输/超时错误原样返回，避免误判并保留原始错误。
func normalizeAliyunCaptchaError(err error) error {
	var teaErr *tea.SDKError
	if errors.As(err, &teaErr) && teaErr != nil {
		if code, ok := aliyunCaptchaAPIErrorCode(tea.StringValue(teaErr.Code)); ok {
			return &service.AliyunCaptchaAPIError{
				Code:    code,
				Message: tea.StringValue(teaErr.Message),
			}
		}
		return err
	}
	var daraErr *dara.SDKError
	if errors.As(err, &daraErr) && daraErr != nil {
		if code, ok := aliyunCaptchaAPIErrorCode(dara.StringValue(daraErr.Code)); ok {
			return &service.AliyunCaptchaAPIError{
				Code:    code,
				Message: dara.StringValue(daraErr.Message),
			}
		}
		return err
	}
	return err
}

func aliyunCaptchaAPIErrorCode(raw string) (string, bool) {
	code := strings.TrimSpace(raw)
	if code == "" || code == "<nil>" {
		return "", false
	}
	return code, true
}
