# 在 Apple Silicon macOS 上部署远端 Live 签名服务

Linux（或其他非 macOS 平台）部署的 Sub2API 可以通过 HTTPS 向 Apple Silicon macOS 主机（例如 Mac mini）请求 ChatGPT DeviceCheck Live attestation。请在 macOS 签名主机上安装官方 ChatGPT.app，并让签名进程在登录到图形会话的用户下运行（签名时会读取该用户的 macOS 显示器信号）。

## 1. 签发 mTLS 证书

使用专用私有 CA 签发两张 PEM 证书。macOS 服务端证书须包含 `serverAuth`，SAN 填写 Sub2API 实际访问的 DNS 名，直接使用 IP 时填写 `IP:` SAN；Sub2API 客户端证书须包含 `clientAuth`。以下命令使用示例 DNS 名 `signer.example.net`，请替换为签名主机的内网 DNS 名。

在受控的签发环境中创建 CA（命令会要求为 CA 私钥设置口令）：

```sh
umask 077
openssl req -x509 -newkey rsa:3072 -sha256 -days 3650 \
  -keyout ca.key -out ca.pem -subj '/CN=Sub2API Live Signer CA' \
  -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign'
```

在各自的主机上生成私钥和 CSR，仅将 CSR 交给 CA 签发：

```sh
# macOS 签名主机
umask 077
openssl req -new -newkey rsa:2048 -nodes -keyout server.key -out server.csr \
  -subj '/CN=signer.example.net'

# Linux Sub2API 主机
umask 077
openssl req -new -newkey rsa:2048 -nodes -keyout sub2api-client.key -out sub2api-client.csr \
  -subj '/CN=sub2api-live-client'
```

在 CA 主机上签发证书：

```sh
cat > server.ext <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=serverAuth
subjectAltName=DNS:signer.example.net
EOF
cat > client.ext <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=clientAuth
EOF
openssl x509 -req -sha256 -days 90 -in server.csr -out server.pem \
  -CA ca.pem -CAkey ca.key -CAcreateserial -extfile server.ext
openssl x509 -req -sha256 -days 90 -in sub2api-client.csr -out sub2api-client.pem \
  -CA ca.pem -CAkey ca.key -CAcreateserial -extfile client.ext
```

将 `server.pem` 和 `ca.pem` 分发给 macOS 签名主机，将 `sub2api-client.pem` 和 `ca.pem` 分发给 Sub2API 主机。将两端叶证书私钥权限设为 `0600`，CA 私钥留在签发环境；换发证书后重启对应进程以重新加载。

## 2. 在 macOS 签名主机上运行签名服务

将 `server.pem`、`server.key` 和 `ca.pem` 放入签名用户的 `~/.config/live-attestation-signer/`。在仓库根目录执行以下命令构建并启动（`192.0.2.10` 为示例，请替换为实际内网 IP，并让 `signer.example.net` 指向该 IP）：

```sh
mkdir -p "$HOME/.local/bin"
(cd backend && go build -trimpath -o "$HOME/.local/bin/live-attestation-signer" ./cmd/live-attestation-signer)
"$HOME/.local/bin/live-attestation-signer" \
  --listen 192.0.2.10:18443 \
  --tls-cert "$HOME/.config/live-attestation-signer/server.pem" \
  --tls-key "$HOME/.config/live-attestation-signer/server.key" \
  --tls-client-ca "$HOME/.config/live-attestation-signer/ca.pem"
```

`--listen` 默认是 `127.0.0.1:18443`。非回环地址强制要求 TLS 1.2 或更高版本。配置 `--tls-client-ca` 可启用 mTLS，设置 `LIVE_ATTESTATION_SIGNER_TOKEN` 可启用 Bearer 鉴权；两种鉴权同时配置时，两个端点均须通过两种校验。`--max-concurrent` 默认为 `2`，`--timeout` 默认为 `10s`。仅本地测试可用 `--allow-insecure-loopback` 在数字回环地址上监听 HTTP。

验证前台启动后，停止该进程，再将 [LaunchAgent 示例](com.sub2api.live-attestation-signer.plist) 复制到 `~/Library/LaunchAgents/`，替换其中的内网 IP 和 `/Users/signer`，并以已登录图形会话的签名用户加载：

```sh
launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/com.sub2api.live-attestation-signer.plist"
launchctl print "gui/$(id -u)/com.sub2api.live-attestation-signer"
```

卸载时执行 `launchctl bootout "gui/$(id -u)/com.sub2api.live-attestation-signer"`。示例使用 mTLS，plist 中无需配置 Bearer 凭证。

## 3. 配置 Sub2API 并验证

将以下配置合并到 Sub2API 的 `config.yaml`，使用 Sub2API 进程可读的证书路径（容器部署应将证书目录只读挂载到容器内，并填写容器内的路径）：

```yaml
gateway:
  live_attestation:
    remote_url: "https://signer.example.net:18443"
    tls_ca_file: "/run/secrets/live-signer/ca.pem"
    tls_cert_file: "/run/secrets/live-signer/sub2api-client.pem"
    tls_key_file: "/run/secrets/live-signer/sub2api-client.key"
    timeout_seconds: 15
```

各字段也可通过环境变量设置：`GATEWAY_LIVE_ATTESTATION_REMOTE_URL`、`GATEWAY_LIVE_ATTESTATION_TLS_CA_FILE`、`GATEWAY_LIVE_ATTESTATION_TLS_CERT_FILE`、`GATEWAY_LIVE_ATTESTATION_TLS_KEY_FILE`、`GATEWAY_LIVE_ATTESTATION_TIMEOUT_SECONDS`。启用 Bearer 时，将同一凭证注入 Sub2API 的 `GATEWAY_LIVE_ATTESTATION_AUTH_TOKEN`（`auth_token`）。超时范围为 1–120 秒；`allow_insecure_loopback`（`GATEWAY_LIVE_ATTESTATION_ALLOW_INSECURE_LOOPBACK`）默认关闭，仅允许数字回环 IP 的 HTTP 测试地址。

`remote_url` 留空时完全保留原有本地行为：Apple Silicon macOS 使用本机 ChatGPT.app，Linux 与 Windows 显示平台不支持。配置远端地址后，无效配置会使 Sub2API 启动失败（fail-closed），签名服务不可达会使 Live 请求失败而不会静默降级。

从 Sub2API 主机验证 mTLS 与运行环境（签发验证仅输出 HTTP 状态码，避免打印 attestation 明文）：

```sh
curl --fail --silent --show-error --max-time 15 \
  --cacert ca.pem --cert sub2api-client.pem --key sub2api-client.key \
  https://signer.example.net:18443/v1/health
curl --fail --silent --show-error --max-time 15 --output /dev/null --write-out '%{http_code}\n' \
  --cacert ca.pem --cert sub2api-client.pem --key sub2api-client.key \
  --request POST https://signer.example.net:18443/v1/attestation
```

重启 Sub2API 后，在后台支持 Live 的 OpenAI 或 Composite 分组中即可启用「允许访问 Live」。

## 签名协议

| 请求 | 成功响应（HTTP 200） |
| --- | --- |
| `GET /v1/health` | `{"status":"ok","chatgpt_app_ready":true}`，检查本机签名运行环境 |
| `POST /v1/attestation` | `{"attestation":"…"}`，签发一份证明 |

两个请求均要求空请求体，并附加 `Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`。错误响应通过 `code` 字段标识原因：`chatgpt_app_missing` 与 `unsupported_platform` 返回 503，`unauthorized` 返回 401，`busy` 返回 429，`timeout` 返回 504，`provider_error` 返回 500。未通过 mTLS 校验的请求会在 TLS 握手阶段直接拒绝。
