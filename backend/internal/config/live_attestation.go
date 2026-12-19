package config

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/spf13/viper"
)

type GatewayLiveAttestationConfig struct {
	RemoteURL             string `mapstructure:"remote_url"`
	AuthToken             string `mapstructure:"auth_token"`
	TLSCAFile             string `mapstructure:"tls_ca_file"`
	TLSCertFile           string `mapstructure:"tls_cert_file"`
	TLSKeyFile            string `mapstructure:"tls_key_file"`
	TimeoutSeconds        int    `mapstructure:"timeout_seconds"`
	AllowInsecureLoopback bool   `mapstructure:"allow_insecure_loopback"`
}

func (c GatewayLiveAttestationConfig) remoteOptions() liveattestation.RemoteOptions {
	return liveattestation.RemoteOptions{
		RemoteURL:             c.RemoteURL,
		AuthToken:             c.AuthToken,
		TLSCAFile:             c.TLSCAFile,
		TLSCertFile:           c.TLSCertFile,
		TLSKeyFile:            c.TLSKeyFile,
		TimeoutSeconds:        c.TimeoutSeconds,
		AllowInsecureLoopback: c.AllowInsecureLoopback,
	}
}

func (c GatewayLiveAttestationConfig) newRemoteProvider() (liveattestation.Provider, error) {
	provider, err := liveattestation.NewRemoteProvider(c.remoteOptions())
	if err != nil {
		return nil, fmt.Errorf("gateway.live_attestation: %w", err)
	}
	return provider, nil
}

// Viper 的弱类型解码会截断小数、将数字转为布尔值，并可能在类型错误中回显输入。
func validateLiveAttestationInput() error {
	if _, ok := viper.Get("gateway.live_attestation.auth_token").(string); !ok {
		return fmt.Errorf("gateway.live_attestation.auth_token must be a string")
	}
	remoteURL, ok := viper.Get("gateway.live_attestation.remote_url").(string)
	if !ok {
		return fmt.Errorf("gateway.live_attestation.remote_url must be a string")
	}
	if remoteURL == "" {
		return nil
	}
	seconds, err := strictLiveAttestationInt(viper.Get("gateway.live_attestation.timeout_seconds"))
	if err != nil || seconds < 1 || seconds > liveattestation.MaxRemoteTimeoutSeconds {
		return fmt.Errorf("gateway.live_attestation.timeout_seconds must be an integer between 1 and %d", liveattestation.MaxRemoteTimeoutSeconds)
	}
	switch value := viper.Get("gateway.live_attestation.allow_insecure_loopback").(type) {
	case bool:
		return nil
	case string:
		if _, err := strconv.ParseBool(value); err == nil {
			return nil
		}
	}
	return fmt.Errorf("gateway.live_attestation.allow_insecure_loopback must be a boolean")
}

func strictLiveAttestationInt(value any) (int, error) {
	switch v := value.(type) {
	case int:
		return v, nil
	case int32:
		return int(v), nil
	case int64:
		if v < math.MinInt || v > math.MaxInt {
			return 0, fmt.Errorf("value %d overflows int", v)
		}
		return int(v), nil
	case uint:
		if uint64(v) > uint64(math.MaxInt) {
			return 0, fmt.Errorf("value %d overflows int", v)
		}
		return int(v), nil
	case uint64:
		if v > uint64(math.MaxInt) {
			return 0, fmt.Errorf("value %d overflows int", v)
		}
		return int(v), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
			return 0, fmt.Errorf("must be a whole number, got %v", v)
		}
		if v < float64(math.MinInt) || v > float64(math.MaxInt) {
			return 0, fmt.Errorf("value %v overflows int", v)
		}
		return int(v), nil
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, fmt.Errorf("must be an integer")
		}
		n, err := strconv.ParseInt(trimmed, 10, strconv.IntSize)
		if err != nil {
			return 0, fmt.Errorf("must be an integer, got %q", v)
		}
		return int(n), nil
	default:
		return 0, fmt.Errorf("unsupported value type %T", value)
	}
}

// LiveAttestationProvider 让管理端能力检查和会话签发复用启动时建立的远端客户端。
func (c *Config) LiveAttestationProvider() liveattestation.Provider {
	if c == nil || c.Gateway.LiveAttestation.RemoteURL == "" {
		return liveattestation.NewProvider()
	}
	if c.remoteLiveAttestation != nil {
		return c.remoteLiveAttestation
	}
	// 直接构造 Config 的调用方也遵循远端配置。启动加载会直接返回初始化错误。
	provider, err := c.Gateway.LiveAttestation.newRemoteProvider()
	if err != nil {
		return failedLiveAttestationProvider{err: err}
	}
	return provider
}

type failedLiveAttestationProvider struct{ err error }

func (p failedLiveAttestationProvider) Check(context.Context) error { return p.err }

func (p failedLiveAttestationProvider) Generate(context.Context) (string, error) {
	return "", p.err
}
