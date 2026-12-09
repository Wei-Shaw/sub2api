package provider

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/shopspring/decimal"
)

const (
	xunhuGateway       = "https://api.xunhupay.com"
	xunhuCreatePath    = "/payment/do.html"
	XunhuQRCodeMinutes = 5
)

var (
	errXunhuRejected = errors.New("xunhupay rejected the request")
	xunhuOrderNumber = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	xunhuAmount      = regexp.MustCompile(`^[0-9]{1,12}(\.[0-9]{1,2})?$`)
	xunhuTitle       = strings.NewReplacer("&", "＆", "\r", " ", "\n", " ")
)

var xunhuHTTPClient = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, Control: xunhuCheckDialAddress}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 5 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	},
}

// Check the actual dial address so a custom gateway cannot reach private hosts.
func xunhuCheckDialAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsGlobalUnicast() || urlvalidator.IsBlockedHost(ip.Unmap().String()) {
		return errors.New("xunhupay gateway must resolve to a public IP address")
	}
	return nil
}

// XunhuPay routes orders through a merchant's configured payment channel in CNY.
type XunhuPay struct {
	appID, secret, gateway, notifyURL, returnURL string
	client                                       *http.Client
}

// NewXunhuPay validates merchant settings before the instance can accept orders.
func NewXunhuPay(_ string, cfg map[string]string) (*XunhuPay, error) {
	appID, secret := strings.TrimSpace(cfg["appId"]), strings.TrimSpace(cfg["appSecret"])
	if appID == "" || secret == "" {
		return nil, errors.New("xunhupay requires appId and appSecret")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg["apiBase"]), "/")
	if base == "" {
		base = xunhuGateway
	}
	base = strings.TrimSuffix(base, xunhuCreatePath)
	base, err := urlvalidator.ValidateHTTPSURL(base, urlvalidator.ValidationOptions{})
	if err != nil || !xunhuHTTPSURL(base) || strings.ContainsAny(base, "?#") {
		return nil, errors.New("xunhupay apiBase must be a public HTTPS base URL")
	}
	notifyURL, returnURL := strings.TrimSpace(cfg["notifyUrl"]), strings.TrimSpace(cfg["returnUrl"])
	if !xunhuHTTPSURL(notifyURL) || !xunhuHTTPSURL(returnURL) {
		return nil, errors.New("xunhupay requires HTTPS notifyUrl and returnUrl")
	}
	if _, err := XunhuBalanceMultiplier(cfg); err != nil {
		return nil, err
	}
	if _, err := XunhuSubscriptionHKDToCNYRate(cfg); err != nil {
		return nil, err
	}
	return &XunhuPay{
		appID: appID, secret: secret, gateway: base, notifyURL: notifyURL, returnURL: returnURL,
		client: xunhuHTTPClient,
	}, nil
}

// XunhuBalanceMultiplier validates the explicit CNY-to-balance conversion.
func XunhuBalanceMultiplier(cfg map[string]string) (float64, error) {
	return xunhuPositiveRate(cfg["balanceMultiplier"], "balanceMultiplier")
}

// XunhuSubscriptionHKDToCNYRate returns zero when HKD plan conversion is disabled.
func XunhuSubscriptionHKDToCNYRate(cfg map[string]string) (float64, error) {
	raw := strings.TrimSpace(cfg["subscriptionHkdToCnyRate"])
	if raw == "" || raw == "0" {
		return 0, nil
	}
	return xunhuPositiveRate(raw, "subscriptionHkdToCnyRate")
}

var xunhuRate = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,6})?$`)

func xunhuPositiveRate(raw, field string) (float64, error) {
	raw = strings.TrimSpace(raw)
	if xunhuRate.MatchString(raw) {
		rate, _ := strconv.ParseFloat(raw, 64)
		if rate > 0 && rate <= 1000 {
			return rate, nil
		}
	}
	return 0, fmt.Errorf("xunhupay %s must be between 0.000001 and 1000 with up to six decimals", field)
}

// Name is the merchant-provider display name.
func (p *XunhuPay) Name() string { return "XunhuPay" }

// ProviderKey identifies the provider in orders and callbacks.
func (p *XunhuPay) ProviderKey() string { return payment.TypeXunhuPay }

// SupportedTypes exposes the independent XunhuPay checkout method.
func (p *XunhuPay) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeXunhuPay, payment.TypeXunhuAlipay, payment.TypeXunhuWxpay}
}

// CreatePayment creates a hosted checkout using the amount recorded on the order.
func (p *XunhuPay) CreatePayment(ctx context.Context, req payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	minor, err := xunhuMinorAmount(req.Amount)
	if err != nil || !xunhuOrderNumber.MatchString(req.OrderID) {
		return nil, errors.New("xunhupay invalid order reference or amount")
	}
	returnURL := p.returnURL
	if req.ReturnURL != "" && xunhuHTTPSURL(req.ReturnURL) {
		returnURL = req.ReturnURL
	}
	result, err := p.request(ctx, xunhuCreatePath, map[string]string{
		"version": "1.1", "trade_order_id": req.OrderID, "total_fee": decimal.New(minor, -2).StringFixed(2),
		"title": xunhuTitle.Replace(req.Subject), "notify_url": p.notifyURL, "return_url": returnURL,
	})
	if err != nil {
		return nil, err
	}
	response := &payment.CreatePaymentResponse{TradeNo: result.OpenOrderID, Currency: payment.DefaultPaymentCurrency}
	if req.IsMobile {
		if xunhuHTTPSURL(result.URL) {
			response.PayURL = result.URL
		} else if xunhuHTTPSURL(result.MobileURL) {
			response.PayURL = result.MobileURL
		} else {
			return nil, errors.New("xunhupay did not return a valid mobile checkout URL")
		}
	} else if xunhuHTTPSURL(result.QRURL) {
		response.QRCode = result.QRURL
	} else {
		return nil, errors.New("xunhupay did not return a valid desktop QR image URL")
	}
	return response, nil
}

// QueryOrder reconciles a payment by the merchant order reference.
func (p *XunhuPay) QueryOrder(ctx context.Context, orderID string) (*payment.QueryOrderResponse, error) {
	result, err := p.query(ctx, orderID)
	if err != nil {
		return nil, err
	}
	status := payment.ProviderStatusPending
	var amount float64
	switch result.Status {
	case "OD":
		minor, err := xunhuMinorAmount(result.TotalFee.String())
		if err != nil {
			return nil, errors.New("xunhupay paid query lacks a valid amount")
		}
		status, amount = payment.ProviderStatusPaid, payment.MinorUnitToAmount(minor, payment.DefaultPaymentCurrency)
	case "CD", "WD":
		status = payment.ProviderStatusFailed
	case "WP":
	default:
		return nil, errors.New("xunhupay query returned an unknown status")
	}
	return &payment.QueryOrderResponse{TradeNo: result.OpenOrderID, Status: status, Amount: amount, Metadata: p.metadata()}, nil
}

// VerifyNotification authenticates the form data and binds it to this merchant.
func (p *XunhuPay) VerifyNotification(_ context.Context, body string, _ map[string]string) (*payment.PaymentNotification, error) {
	values, err := url.ParseQuery(body)
	if err != nil {
		return nil, errors.New("xunhupay invalid callback form")
	}
	params := make(map[string]string, len(values))
	for key, entries := range values {
		// The vendor's signing format does not escape separators.
		if len(entries) != 1 || key == "" || strings.ContainsAny(key+entries[0], "&\r\n") || strings.Contains(key, "=") {
			return nil, errors.New("xunhupay ambiguous callback parameters")
		}
		params[key] = entries[0]
	}
	expectedHash := xunhuSign(params, p.secret)
	if subtle.ConstantTimeCompare([]byte(expectedHash), []byte(strings.ToLower(params["hash"]))) != 1 || params["appid"] != p.appID {
		return nil, errors.New("xunhupay callback signature or merchant mismatch")
	}
	status := payment.NotificationStatusSuccess
	switch params["status"] {
	case "OD":
	case "CD":
		status = payment.NotificationStatusRefunded
	default:
		return nil, nil
	}
	minor, err := xunhuMinorAmount(params["total_fee"])
	if err != nil || !xunhuOrderNumber.MatchString(params["trade_order_id"]) || strings.TrimSpace(params["open_order_id"]) == "" {
		return nil, errors.New("xunhupay callback has an invalid amount or order reference")
	}
	if status == payment.NotificationStatusRefunded && params["refund_fee"] != "" {
		refunded, err := xunhuMinorAmount(params["refund_fee"])
		if err != nil || refunded != minor {
			return nil, errors.New("xunhupay callback refund amount differs from the original charge")
		}
	}
	return &payment.PaymentNotification{
		OrderID: params["trade_order_id"], TradeNo: params["open_order_id"],
		Amount: payment.MinorUnitToAmount(minor, payment.DefaultPaymentCurrency),
		Status: status, Metadata: p.metadata(),
	}, nil
}

// ConfirmNotification independently verifies the paid order before crediting balance.
func (p *XunhuPay) ConfirmNotification(ctx context.Context, n *payment.PaymentNotification) error {
	result, err := p.query(ctx, n.OrderID)
	if err != nil {
		return err
	}
	if result.Status != "OD" || result.OpenOrderID != n.TradeNo {
		return errors.New("xunhupay query did not confirm the callback order")
	}
	// Some query responses omit total_fee. The signed callback still supplies
	// the amount, which fulfillment compares with the amount stored on the order.
	if result.TotalFee != "" {
		minor, err := xunhuMinorAmount(result.TotalFee.String())
		if err != nil || payment.MinorUnitToAmount(minor, payment.DefaultPaymentCurrency) != n.Amount {
			return errors.New("xunhupay query amount does not match callback")
		}
	}
	return nil
}

// query resolves the vendor's current status for a merchant order number.
func (p *XunhuPay) query(ctx context.Context, orderID string) (*xunhuResult, error) {
	if !xunhuOrderNumber.MatchString(orderID) {
		return nil, errors.New("xunhupay invalid merchant order reference")
	}
	result, err := p.request(ctx, "/payment/query.html", map[string]string{"out_trade_order": orderID})
	if err != nil {
		return nil, err
	}
	if result.OrderID != "" && result.OrderID != orderID {
		return nil, errors.New("xunhupay query returned a different order")
	}
	if result.Status == "OD" && strings.TrimSpace(result.OpenOrderID) == "" {
		return nil, errors.New("xunhupay paid query lacks an upstream order ID")
	}
	return result, nil
}

type xunhuResult struct {
	OpenOrderID  string      `json:"open_order_id"`
	OrderID      string      `json:"trade_order_id"`
	Status       string      `json:"status"`
	TotalFee     json.Number `json:"total_fee"`
	URL          string      `json:"url"`
	MobileURL    string      `json:"url_h5"`
	QRURL        string      `json:"url_qrcode"`
	RefundID     string      `json:"out_refund_no"`
	RefundStatus string      `json:"refund_status"`
	RefundFee    json.Number `json:"refund_fee"`
}

// request sends a signed JSON request and accepts the documented flat or nested result.
func (p *XunhuPay) request(ctx context.Context, path string, params map[string]string) (*xunhuResult, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("xunhupay generate nonce: %w", err)
	}
	params["appid"] = p.appID
	params["time"] = strconv.FormatInt(time.Now().Unix(), 10)
	params["nonce_str"] = hex.EncodeToString(nonce[:])
	params["hash"] = xunhuSign(params, p.secret)
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.gateway+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("xunhupay request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("xunhupay HTTP status %d", resp.StatusCode)
	}
	var envelope struct {
		xunhuResult
		ErrorCode *json.Number `json:"errcode"`
		Data      *xunhuResult `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope); err != nil {
		return nil, fmt.Errorf("xunhupay invalid response: %w", err)
	}
	if envelope.ErrorCode == nil {
		return nil, errors.New("xunhupay response lacks an error code")
	}
	if code := envelope.ErrorCode.String(); code != "0" {
		return nil, fmt.Errorf("%w (errcode %s)", errXunhuRejected, code)
	}
	if envelope.Data != nil {
		return envelope.Data, nil
	}
	return &envelope.xunhuResult, nil
}

// xunhuSign implements the vendor's MD5 protocol with lexicographically sorted keys.
func xunhuSign(params map[string]string, secret string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k != "hash" && v != "" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+params[k])
	}
	digest := md5.Sum([]byte(strings.Join(pairs, "&") + secret))
	return hex.EncodeToString(digest[:])
}

// xunhuMinorAmount accepts only positive amounts representable in CNY minor units.
func xunhuMinorAmount(raw string) (int64, error) {
	if !xunhuAmount.MatchString(raw) {
		return 0, errors.New("xunhupay invalid amount")
	}
	minor, err := payment.AmountToMinorUnit(raw, payment.DefaultPaymentCurrency)
	if err != nil || minor <= 0 {
		return 0, errors.New("xunhupay invalid amount")
	}
	return minor, nil
}

// xunhuHTTPSURL accepts browser and provider URLs with an HTTPS origin.
func xunhuHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

// metadata carries the identity fields verified against the order snapshot.
func (p *XunhuPay) metadata() map[string]string {
	return map[string]string{"appid": p.appID, "currency": payment.DefaultPaymentCurrency}
}

func (p *XunhuPay) MerchantIdentityMetadata() map[string]string {
	return p.metadata()
}
