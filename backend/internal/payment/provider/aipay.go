package provider

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/smartwalle/alipay/v3"
)

// AIPay routes a separate user-facing AI付 method through the existing Alipay
// gateway implementation while keeping its provider identity and orders isolated.
type AIPay struct {
	*Alipay
}

const aiPayKeyFile = "/run/secrets/aipay-key"

func NewAIPay(instanceID string, config map[string]string) (*AIPay, error) {
	isolatedConfig := make(map[string]string, len(config)+1)
	for key, value := range config {
		isolatedConfig[key] = value
	}
	isolatedConfig["paymentMode"] = "redirect"
	// File mode is restricted to a single deployment-managed secret mount.
	if path := os.Getenv("SUB2API_AIPAY_KEY_FILE"); path != "" {
		if path != aiPayKeyFile {
			return nil, fmt.Errorf("invalid AI Pay secret mount")
		}
		if (instanceID != "_validate_" && instanceID != os.Getenv("SUB2API_AIPAY_INSTANCE")) || isolatedConfig["appId"] != os.Getenv("SUB2API_AIPAY_APP_ID") ||
			isolatedConfig["sellerId"] != os.Getenv("SUB2API_AIPAY_SELLER_ID") ||
			fmt.Sprintf("%x", sha256.Sum256([]byte(isolatedConfig["publicKey"]))) != os.Getenv("SUB2API_AIPAY_PUBLIC_SHA256") {
			return nil, fmt.Errorf("aipay merchant does not match mounted credentials")
		}
		root, err := os.OpenRoot("/run/secrets")
		if err != nil {
			return nil, fmt.Errorf("aipay signing key unavailable")
		}
		defer func() { _ = root.Close() }()
		raw, err := root.ReadFile("aipay-key")
		if err != nil {
			return nil, fmt.Errorf("aipay signing key unavailable")
		}
		isolatedConfig["privateKey"] = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff")), "AIPAY_PRIVATE_PKCS_KEY=")
	}
	alipayProvider, err := NewAlipay(instanceID, isolatedConfig)
	if err != nil {
		return nil, err
	}
	return &AIPay{Alipay: alipayProvider}, nil
}

func (a *AIPay) MerchantIdentityMetadata() map[string]string {
	return map[string]string{"app_id": a.config["appId"], "seller_id": a.config["sellerId"]}
}

// ValidateAIPayConfig parses the RSA keys without opening a gateway connection.
func ValidateAIPayConfig(cfg map[string]string) error {
	a, err := NewAIPay("_validate_", cfg)
	if err != nil || !validSellerID.MatchString(cfg["sellerId"]) || !validSellerID.MatchString(cfg["appId"]) {
		return fmt.Errorf("invalid AI Pay merchant configuration")
	}
	if _, err = a.getClient(); err != nil {
		return fmt.Errorf("invalid AI Pay RSA2 keys")
	}
	return nil
}

func (a *AIPay) Name() string        { return "AI付" }
func (a *AIPay) ProviderKey() string { return payment.TypeAIPay }
func (a *AIPay) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeAIPay}
}

// Vibe Pay uses the same page checkout on desktop and H5.
func (a *AIPay) CreatePayment(ctx context.Context, req payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	if req.PaymentType != payment.TypeAIPay || req.OrderID == "" || !validSellerID.MatchString(a.config["sellerId"]) {
		return nil, fmt.Errorf("invalid aipay order or seller")
	}
	if _, err := aiPayAmount(req.Amount); err != nil {
		return nil, err
	}
	req.IsMobile = false
	req.AlipayMobilePrecreate = false
	return a.Alipay.CreatePayment(ctx, req)
}

var aiPayOrderRef = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var validSellerID = regexp.MustCompile("^[0-9]{16}$")
var aiPayMoney = regexp.MustCompile("^[0-9]{1,9}([.][0-9]{1,2})?$")

func aiPayAmount(raw string) (float64, error) {
	if aiPayMoney.MatchString(raw) {
		cents, err := payment.AmountToMinorUnit(raw, "CNY")
		if err == nil && cents > 0 && cents <= 10000000000 {
			return payment.MinorUnitToAmount(cents, "CNY"), nil
		}
	}
	return 0, fmt.Errorf("invalid aipay total_amount")
}

func (a *AIPay) VerifyNotification(ctx context.Context, raw string, headers map[string]string) (*payment.PaymentNotification, error) {
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid aipay notification")
	}
	for _, vals := range v {
		if len(vals) != 1 {
			return nil, fmt.Errorf("ambiguous aipay notification")
		}
	}
	if v.Get("sign_type") != "RSA2" || !aiPayOrderRef.MatchString(v.Get("out_trade_no")) || v.Get("app_id") != a.config["appId"] || !validSellerID.MatchString(a.config["sellerId"]) || v.Get("seller_id") != a.config["sellerId"] ||
		v.Get("trade_no") == "" || v.Get("out_trade_no") == "" || v.Get("refund_fee") != "" || v.Get("gmt_refund") != "" || v.Get("out_biz_no") != "" {
		return nil, fmt.Errorf("invalid aipay notification identity or event")
	}
	amount, err := aiPayAmount(v.Get("total_amount"))
	if err != nil {
		return nil, err
	}
	n, err := a.Alipay.VerifyNotification(ctx, raw, headers)
	if err != nil {
		return nil, err
	}
	if n.OrderID != v.Get("out_trade_no") || n.TradeNo != v.Get("trade_no") {
		return nil, fmt.Errorf("ambiguous aipay transaction")
	}
	n.Amount = amount
	n.Metadata["seller_id"] = v.Get("seller_id")
	return n, nil
}

func (a *AIPay) QueryOrder(ctx context.Context, ref string) (*payment.QueryOrderResponse, error) {
	if ref == "" {
		return nil, fmt.Errorf("missing aipay order number")
	}
	client, err := a.getClient()
	if err != nil {
		return nil, err
	}
	r, err := client.TradeQuery(ctx, alipay.TradeQuery{OutTradeNo: ref})
	if err != nil {
		return nil, fmt.Errorf("aipay trade query failed")
	}
	return a.queryResult(ref, r)
}

func (a *AIPay) queryResult(ref string, r *alipay.TradeQueryRsp) (*payment.QueryOrderResponse, error) {
	if r == nil {
		return nil, fmt.Errorf("empty aipay response")
	}
	resp := &payment.QueryOrderResponse{Status: payment.ProviderStatusPending}
	if r.IsFailure() && r.SubCode == alipayErrTradeNotExist {
		return resp, nil
	}
	if r.Code != alipay.CodeSuccess || r.OutTradeNo != ref || ref == "" || (r.TransCurrency != "" && r.TransCurrency != "CNY") {
		return nil, fmt.Errorf("invalid aipay response or order mismatch")
	}
	switch r.TradeStatus {
	case alipay.TradeStatusSuccess, alipay.TradeStatusFinished:
		if strings.TrimSpace(r.TradeNo) == "" || !validSellerID.MatchString(a.config["sellerId"]) {
			return nil, fmt.Errorf("missing aipay trade or seller")
		}
		amount, err := aiPayAmount(r.TotalAmount)
		if err != nil {
			return nil, err
		}
		resp.Status = payment.ProviderStatusPaid
		resp.Amount = amount
		resp.TradeNo = r.TradeNo
		resp.PaidAt = r.SendPayDate
		resp.Metadata = a.MerchantIdentityMetadata()

	case alipay.TradeStatusClosed:
		resp.Status = payment.ProviderStatusFailed
	case "WAIT_BUYER_PAY":
	default:
		return nil, fmt.Errorf("unrecognized aipay status")
	}
	return resp, nil
}

func (a *AIPay) CancelPayment(ctx context.Context, ref string) error {
	if ref == "" {
		return fmt.Errorf("missing aipay order number")
	}
	client, err := a.getClient()
	if err != nil {
		return err
	}
	r, err := client.TradeClose(ctx, alipay.TradeClose{OutTradeNo: ref})
	if err != nil || r == nil {
		return fmt.Errorf("aipay close unconfirmed")
	}
	if r.IsFailure() && r.SubCode == alipayErrTradeNotExist {
		return nil
	}
	if r.Code != alipay.CodeSuccess || r.OutTradeNo != ref {
		return fmt.Errorf("aipay close unconfirmed")
	}
	return nil
}

var (
	_ payment.Provider                 = (*AIPay)(nil)
	_ payment.CancelableProvider       = (*AIPay)(nil)
	_ payment.RefundQueryProvider      = (*AIPay)(nil)
	_ payment.MerchantIdentityProvider = (*AIPay)(nil)
)
