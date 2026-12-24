package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/crypto/blake2b"
)

// Nano (XNO) 没有商户 API：一笔支付就是向收款账户发送的一个区块。
// 本服务商只做三件事：
//   - 下单时按配置汇率把订单金额冻结为 raw 金额，并叠加一个按订单派生的
//     raw 偏移量，使每个订单的应付金额唯一；
//   - 查询时以只读方式请求运营方自己的节点 RPC，按冻结的 raw 金额精确匹配；
//   - 不持有任何私钥/种子，不包含任何发送代码，因此不支持退款和异步通知。
const (
	nanoHTTPTimeout     = 10 * time.Second
	nanoMaxResponseSize = 1 << 20
	nanoHistoryCount    = 100
	nanoReceivableCount = 100

	// nanoRawDecimals 1 XNO = 10^30 raw。
	nanoRawDecimals = 30
	// nanoQuoteGranularityExp 报价基数截断到 10^-6 XNO（10^24 raw），
	// 订单偏移量始终小于该粒度，不会改变报价本身。
	nanoQuoteGranularityExp = 24
	// nanoOffsetSpace 订单偏移量取值范围 [1, nanoOffsetSpace]，单位 raw。
	nanoOffsetSpace = 999_999_999_999

	nanoTradeNoPrefix = "xno:"
	nanoMaxTradeNoLen = 128

	nanoAddressAlphabet = "13456789abcdefghijkmnopqrstuwxyz"
	nanoAddressBodyLen  = 60
)

var (
	nanoRawPerXNO        = new(big.Int).Exp(big.NewInt(10), big.NewInt(nanoRawDecimals), nil)
	nanoQuoteGranularity = new(big.Int).Exp(big.NewInt(10), big.NewInt(nanoQuoteGranularityExp), nil)

	errNanoPrivateNode = errors.New("nano node address is loopback/private/link-local; set allowPrivateNode=true to allow it")
)

// Nano 是 Nano (XNO) 收款服务商。
type Nano struct {
	instanceID string
	config     map[string]string
	address    string
	nodeURL    string
	xnoPerUnit *big.Rat
	httpClient *http.Client
}

// NewNano 创建 Nano 服务商实例。
// 必填配置：address（收款账户 nano_/xrb_）、nodeUrl（运营方节点 RPC 地址）、
// xnoPerUnit（每 1 单位订单币种对应的 XNO 数量，十进制字符串）。
// 可选配置：allowPrivateNode=true 允许节点地址位于回环/内网/链路本地网段。
func NewNano(instanceID string, config map[string]string) (*Nano, error) {
	for _, k := range []string{"address", "nodeUrl", "xnoPerUnit"} {
		if strings.TrimSpace(config[k]) == "" {
			return nil, fmt.Errorf("nano config missing required key: %s", k)
		}
	}
	cfg := cloneStringMap(config)
	address, err := normalizeNanoAddress(cfg["address"])
	if err != nil {
		return nil, err
	}
	cfg["address"] = address
	allowPrivate := strings.EqualFold(strings.TrimSpace(cfg["allowPrivateNode"]), "true")
	nodeURL, err := normalizeNanoNodeURL(cfg["nodeUrl"], allowPrivate)
	if err != nil {
		return nil, err
	}
	cfg["nodeUrl"] = nodeURL
	rate, ok := new(big.Rat).SetString(strings.TrimSpace(cfg["xnoPerUnit"]))
	if !ok || rate.Sign() <= 0 {
		return nil, fmt.Errorf("nano config xnoPerUnit must be a positive decimal number")
	}
	return &Nano{
		instanceID: instanceID,
		config:     cfg,
		address:    address,
		nodeURL:    nodeURL,
		xnoPerUnit: rate,
		httpClient: newNanoHTTPClient(allowPrivate),
	}, nil
}

func (n *Nano) Name() string        { return "Nano (XNO)" }
func (n *Nano) ProviderKey() string { return payment.TypeNano }
func (n *Nano) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeNano}
}

// MerchantIdentityMetadata 返回收款账户，便于订单快照一致性检查。
func (n *Nano) MerchantIdentityMetadata() map[string]string {
	if n == nil {
		return nil
	}
	return map[string]string{"address": n.address}
}

// CreatePayment 冻结报价并返回 nano: 支付 URI。
// TradeNo 记录冻结的 raw 金额与订单金额，后续 QueryOrder 仅依赖它进行匹配。
func (n *Nano) CreatePayment(_ context.Context, req payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	orderID := strings.TrimSpace(req.OrderID)
	if orderID == "" {
		return nil, fmt.Errorf("nano create payment: order id is required")
	}
	amount, ok := new(big.Rat).SetString(strings.TrimSpace(req.Amount))
	if !ok || amount.Sign() <= 0 {
		return nil, fmt.Errorf("nano create payment: invalid amount %q", req.Amount)
	}
	raw, err := nanoQuoteRaw(amount, n.xnoPerUnit, n.instanceID, orderID)
	if err != nil {
		return nil, err
	}
	tradeNo := nanoTradeNoPrefix + raw.String() + ":" + amount.FloatString(8)
	if len(tradeNo) > nanoMaxTradeNoLen {
		return nil, fmt.Errorf("nano create payment: quoted amount too large")
	}
	uri := nanoPaymentURI(n.address, raw)
	return &payment.CreatePaymentResponse{
		TradeNo:    tradeNo,
		PayURL:     uri,
		QRCode:     uri,
		ResultType: payment.CreatePaymentResultOrderCreated,
	}, nil
}

// QueryOrder 只读查询运营方节点：先查未接收区块（receivable），再查账户历史中
// 已接收的区块（account_history），金额必须与冻结的 raw 金额完全相等。
// 少付、多付都不会被视为已支付（需人工处理）。
func (n *Nano) QueryOrder(ctx context.Context, tradeNo string) (*payment.QueryOrderResponse, error) {
	raw, fiat, err := parseNanoTradeNo(tradeNo)
	if err != nil {
		return nil, err
	}
	hash, err := n.findReceivable(ctx, raw)
	if err != nil {
		return nil, err
	}
	if hash == "" {
		hash, err = n.findReceived(ctx, raw)
		if err != nil {
			return nil, err
		}
	}
	if hash == "" {
		return &payment.QueryOrderResponse{TradeNo: tradeNo, Status: payment.ProviderStatusPending}, nil
	}
	return &payment.QueryOrderResponse{
		TradeNo: hash,
		Status:  payment.ProviderStatusPaid,
		Amount:  fiat,
		Metadata: map[string]string{
			"address":    n.address,
			"amount_raw": raw.String(),
			"block_hash": hash,
		},
	}, nil
}

// VerifyNotification Nano 没有 webhook，任何通知都会被拒绝，不能结算订单。
func (n *Nano) VerifyNotification(_ context.Context, _ string, _ map[string]string) (*payment.PaymentNotification, error) {
	return nil, fmt.Errorf("nano does not support payment notifications")
}

// Refund 不支持：退款需要热钱包发送，本服务商不持有任何密钥。
func (n *Nano) Refund(_ context.Context, _ payment.RefundRequest) (*payment.RefundResponse, error) {
	return nil, infraerrors.BadRequest("NANO_REFUND_UNSUPPORTED", "nano refunds are not supported; refund manually from your own wallet")
}

// nanoQuoteRaw 计算订单应付 raw 金额：floor(amount*rate*10^30 / 10^24)*10^24 + offset。
func nanoQuoteRaw(amount, rate *big.Rat, instanceID, orderID string) (*big.Int, error) {
	total := new(big.Rat).Mul(amount, rate)
	total.Mul(total, new(big.Rat).SetInt(nanoRawPerXNO))
	base := new(big.Int).Quo(total.Num(), total.Denom())
	base.Quo(base, nanoQuoteGranularity)
	if base.Sign() <= 0 {
		return nil, fmt.Errorf("nano create payment: quoted amount is below 0.000001 XNO")
	}
	base.Mul(base, nanoQuoteGranularity)
	return base.Add(base, nanoOrderOffset(instanceID, orderID)), nil
}

// nanoOrderOffset 按订单派生 [1, nanoOffsetSpace] 内的 raw 偏移量。
// 字段以长度前缀拼接，避免不同 (instanceID, orderID) 组合产生相同输入。
func nanoOrderOffset(instanceID, orderID string) *big.Int {
	h := sha256.New()
	for _, part := range []string{"nano-offset", instanceID, orderID} {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(part)))
		_, _ = h.Write(l[:])
		_, _ = h.Write([]byte(part))
	}
	sum := h.Sum(nil)
	v := binary.BigEndian.Uint64(sum[:8]) % nanoOffsetSpace
	return new(big.Int).SetUint64(v + 1)
}

func nanoPaymentURI(address string, raw *big.Int) string {
	return "nano:" + address + "?amount=" + raw.String()
}

func parseNanoTradeNo(tradeNo string) (*big.Int, float64, error) {
	ref := strings.TrimSpace(tradeNo)
	if !strings.HasPrefix(ref, nanoTradeNoPrefix) {
		return nil, 0, fmt.Errorf("nano query: unrecognized trade reference %q", tradeNo)
	}
	parts := strings.Split(strings.TrimPrefix(ref, nanoTradeNoPrefix), ":")
	if len(parts) != 2 {
		return nil, 0, fmt.Errorf("nano query: malformed trade reference %q", tradeNo)
	}
	raw, ok := new(big.Int).SetString(parts[0], 10)
	if !ok || raw.Sign() <= 0 {
		return nil, 0, fmt.Errorf("nano query: malformed raw amount in %q", tradeNo)
	}
	fiat, err := strconv.ParseFloat(parts[1], 64)
	if err != nil || fiat <= 0 {
		return nil, 0, fmt.Errorf("nano query: malformed order amount in %q", tradeNo)
	}
	return raw, fiat, nil
}

type nanoReceivableResponse struct {
	Blocks json.RawMessage `json:"blocks"`
	Error  string          `json:"error"`
}

type nanoReceivableBlock struct {
	Amount string `json:"amount"`
	Source string `json:"source"`
}

func (n *Nano) findReceivable(ctx context.Context, raw *big.Int) (string, error) {
	var resp nanoReceivableResponse
	if err := n.rpc(ctx, map[string]string{
		"action":                 "receivable",
		"account":                n.address,
		"count":                  strconv.Itoa(nanoReceivableCount),
		"threshold":              raw.String(),
		"source":                 "true",
		"include_only_confirmed": "true",
	}, &resp); err != nil {
		return "", err
	}
	if resp.Error != "" {
		return "", fmt.Errorf("nano node receivable error: %s", resp.Error)
	}
	// 没有区块时节点返回 "blocks": ""。
	trimmed := bytes.TrimSpace(resp.Blocks)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", nil
	}
	var blocks map[string]nanoReceivableBlock
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return "", fmt.Errorf("nano node receivable: decode blocks: %w", err)
	}
	for hash, b := range blocks {
		if nanoRawEqual(b.Amount, raw) && isNanoBlockHash(hash) {
			return strings.ToUpper(hash), nil
		}
	}
	return "", nil
}

type nanoHistoryResponse struct {
	History json.RawMessage `json:"history"`
	Error   string          `json:"error"`
}

type nanoHistoryEntry struct {
	Type      string `json:"type"`
	Amount    string `json:"amount"`
	Hash      string `json:"hash"`
	Confirmed string `json:"confirmed"`
}

func (n *Nano) findReceived(ctx context.Context, raw *big.Int) (string, error) {
	var resp nanoHistoryResponse
	if err := n.rpc(ctx, map[string]string{
		"action":  "account_history",
		"account": n.address,
		"count":   strconv.Itoa(nanoHistoryCount),
	}, &resp); err != nil {
		return "", err
	}
	if resp.Error != "" {
		// 账户尚未打开时没有历史，视为未支付。
		if strings.Contains(strings.ToLower(resp.Error), "account not found") {
			return "", nil
		}
		return "", fmt.Errorf("nano node account_history error: %s", resp.Error)
	}
	trimmed := bytes.TrimSpace(resp.History)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return "", nil
	}
	var entries []nanoHistoryEntry
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return "", fmt.Errorf("nano node account_history: decode history: %w", err)
	}
	for _, e := range entries {
		if e.Type != "receive" || strings.EqualFold(e.Confirmed, "false") {
			continue
		}
		if nanoRawEqual(e.Amount, raw) && isNanoBlockHash(e.Hash) {
			return strings.ToUpper(e.Hash), nil
		}
	}
	return "", nil
}

func nanoRawEqual(s string, raw *big.Int) bool {
	v, ok := new(big.Int).SetString(strings.TrimSpace(s), 10)
	return ok && v.Cmp(raw) == 0
}

func isNanoBlockHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (n *Nano) rpc(ctx context.Context, payload map[string]string, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("nano rpc marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.nodeURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("nano rpc request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("nano rpc %s: %w", payload["action"], err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, nanoMaxResponseSize))
	if err != nil {
		return fmt.Errorf("nano rpc read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("nano rpc %s: unexpected HTTP status %d", payload["action"], resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("nano rpc %s: decode response: %w", payload["action"], err)
	}
	return nil
}

// newNanoHTTPClient 创建访问节点的 HTTP 客户端：
// 不使用环境代理（保证地址检查作用于节点本身）、拒绝跟随重定向、
// 在建立连接时检查实际 IP，除非 allowPrivate 否则拒绝回环/内网/链路本地地址。
func newNanoHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: nanoHTTPTimeout}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || isNanoForbiddenIP(ip) {
				return errNanoPrivateNode
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: nanoHTTPTimeout,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: nanoHTTPTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("nano node redirects are not followed")
		},
	}
}

func isNanoForbiddenIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	// 100.64.0.0/10 运营商级 NAT 地址同样视为内网。
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64 {
		return true
	}
	return false
}

func normalizeNanoNodeURL(raw string, allowPrivate bool) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return "", fmt.Errorf("nano config nodeUrl must be an HTTP(S) URL")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("nano config nodeUrl must not contain credentials")
	}
	if !allowPrivate {
		host := strings.ToLower(parsed.Hostname())
		if host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return "", errNanoPrivateNode
		}
		if ip := net.ParseIP(host); ip != nil && isNanoForbiddenIP(ip) {
			return "", errNanoPrivateNode
		}
	}
	parsed.Fragment = ""
	return parsed.String(), nil
}

// normalizeNanoAddress 校验 nano_/xrb_ 地址（字母表、长度、blake2b 5 字节校验和），
// 并统一返回 nano_ 前缀形式。
func normalizeNanoAddress(raw string) (string, error) {
	addr := strings.ToLower(strings.TrimSpace(raw))
	var body string
	switch {
	case strings.HasPrefix(addr, "nano_"):
		body = strings.TrimPrefix(addr, "nano_")
	case strings.HasPrefix(addr, "xrb_"):
		body = strings.TrimPrefix(addr, "xrb_")
	default:
		return "", fmt.Errorf("nano config address must start with nano_ or xrb_")
	}
	if len(body) != nanoAddressBodyLen {
		return "", fmt.Errorf("nano config address has invalid length")
	}
	if body[0] != '1' && body[0] != '3' {
		return "", fmt.Errorf("nano config address is invalid")
	}
	// 52 字符 = 260 位：4 位前导零 + 32 字节公钥；之后 8 字符 = 5 字节校验和。
	pub, err := nanoDecodeBase32(body[:52], 260)
	if err != nil {
		return "", err
	}
	if pub[0] != 0 {
		return "", fmt.Errorf("nano config address is invalid")
	}
	checksum, err := nanoDecodeBase32(body[52:], 40)
	if err != nil {
		return "", err
	}
	h, err := blake2b.New(5, nil)
	if err != nil {
		return "", fmt.Errorf("nano address checksum: %w", err)
	}
	_, _ = h.Write(pub[1:])
	sum := h.Sum(nil)
	for i := 0; i < 5; i++ {
		if sum[i] != checksum[4-i] {
			return "", fmt.Errorf("nano config address checksum mismatch")
		}
	}
	return "nano_" + body, nil
}

// nanoDecodeBase32 把 Nano base32 字符串解码为大端字节（按 bits 位数左侧补零到整字节）。
func nanoDecodeBase32(s string, bits int) ([]byte, error) {
	v := new(big.Int)
	for i := 0; i < len(s); i++ {
		idx := strings.IndexByte(nanoAddressAlphabet, s[i])
		if idx < 0 {
			return nil, fmt.Errorf("nano config address contains invalid character")
		}
		v.Lsh(v, 5)
		v.Or(v, big.NewInt(int64(idx)))
	}
	out := make([]byte, (bits+7)/8)
	return v.FillBytes(out), nil
}
