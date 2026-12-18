package repository

import (
	"context"
	"errors"
	"net"
	"net/url"
	"reflect"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

// 代理分支(socks5 / http CONNECT)与直连分支必须同样挂官方头序重写:
// 账号走代理时上游看到的 TLS 握手与请求头序应当与直连一致。
// 判据用闭包代码指针:wrapClaudeAlignedDialTLS 返回的闭包来自同一函数字面量,
// 其 reflect.Pointer 与被装饰 dial 的原始方法值指针不同。
func alignedDialCodePointer() reflect.Value {
	stub := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, errors.New("unused")
	}
	return reflect.ValueOf(wrapClaudeAlignedDialTLS(stub))
}

func TestAlignedRewriteAppliesToProxyBranches(t *testing.T) {
	want := alignedDialCodePointer().Pointer()
	claudeProfile := tlsfingerprint.ClaudeCodeBunProfile()

	cases := []struct {
		name     string
		proxyURL string
	}{
		{name: "socks5", proxyURL: "socks5://user:pass@proxy.example:1080"},
		{name: "http-connect", proxyURL: "http://user:pass@proxy.example:3128"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := url.Parse(tc.proxyURL)
			require.NoError(t, err)
			transport, err := buildUpstreamTransportWithTLSFingerprint(poolSettings{}, parsed, claudeProfile)
			require.NoError(t, err)
			require.NotNil(t, transport.DialTLSContext)
			require.Equal(t, want, reflect.ValueOf(transport.DialTLSContext).Pointer(),
				"proxy branch must return the claude aligned decorated dialer")
			require.Nil(t, transport.Proxy)
		})
	}
}

// 未知画像(如 plain "test")在代理分支维持原状——不引入行为变化。
func TestAlignedRewriteSkippedForUnknownProfileOnProxyBranches(t *testing.T) {
	parsed, err := url.Parse("socks5://user:pass@proxy.example:1080")
	require.NoError(t, err)
	transport, err := buildUpstreamTransportWithTLSFingerprint(poolSettings{}, parsed, &tlsfingerprint.Profile{Name: "test"})
	require.NoError(t, err)
	require.NotNil(t, transport.DialTLSContext)
	require.NotEqual(t, alignedDialCodePointer().Pointer(), reflect.ValueOf(transport.DialTLSContext).Pointer())
}
