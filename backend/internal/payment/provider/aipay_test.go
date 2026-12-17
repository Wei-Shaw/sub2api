//go:build unit

package provider

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/url"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/smartwalle/alipay/v3"
	"github.com/smartwalle/nsign"
)

func TestAIPayRejectsUnexpectedSecretMount(t *testing.T) {
	for _, path := range []string{"relative-key", "/run/secrets/other", "/run/secrets/../aipay-key"} {
		t.Setenv("SUB2API_AIPAY_KEY_FILE", path)
		if _, err := NewAIPay("test", nil); err == nil || err.Error() != "invalid AI Pay secret mount" {
			t.Fatalf("unexpected secret path was not rejected before reading credentials")
		}
	}
	t.Setenv("SUB2API_AIPAY_KEY_FILE", aiPayKeyFile)
	t.Setenv("SUB2API_AIPAY_INSTANCE", "other")
	if _, err := NewAIPay("test", nil); err == nil || err.Error() != "aipay merchant does not match mounted credentials" {
		t.Fatal("unexpected instance was not rejected")
	}
}

func TestNewAIPayKeepsIndependentProviderIdentity(t *testing.T) {
	config := map[string]string{
		"appId":      "app-test",
		"privateKey": "private-test",
	}
	provider, err := NewAIPay("instance-1", config)
	if err != nil {
		t.Fatalf("NewAIPay returned error: %v", err)
	}
	if provider.ProviderKey() != payment.TypeAIPay {
		t.Fatalf("ProviderKey() = %q, want %q", provider.ProviderKey(), payment.TypeAIPay)
	}
	if got := provider.SupportedTypes(); len(got) != 1 || got[0] != payment.TypeAIPay {
		t.Fatalf("SupportedTypes() = %v, want only %q", got, payment.TypeAIPay)
	}
	if provider.Name() != "AI付" {
		t.Fatalf("Name() = %q, want AI付", provider.Name())
	}
	if provider.Alipay.instanceID != "instance-1" {
		t.Fatalf("embedded Alipay instanceID = %q", provider.Alipay.instanceID)
	}
	if provider.Alipay.config["paymentMode"] != "redirect" {
		t.Fatalf("default paymentMode = %q, want page-pay redirect", provider.Alipay.config["paymentMode"])
	}
	if _, exists := config["paymentMode"]; exists {
		t.Fatal("NewAIPay mutated the caller's configuration")
	}
}

func TestNewAIPayRequiresWebCheckout(t *testing.T) {
	provider, err := NewAIPay("instance-1", map[string]string{
		"appId":       "app-test",
		"privateKey":  "private-test",
		"paymentMode": "qrcode",
	})
	if err != nil {
		t.Fatalf("NewAIPay returned error: %v", err)
	}
	if provider.Alipay.config["paymentMode"] != "redirect" {
		t.Fatalf("paymentMode = %q, want redirect", provider.Alipay.config["paymentMode"])
	}
}

func TestAIPayVerifiesRSA2NotificationAndRejectsTampering(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)}))
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: mustMarshalPublicKey(t, &privateKey.PublicKey)}))
	provider, err := NewAIPay("aipay-notify", map[string]string{
		"appId": "aipay-app-test", "sellerId": "2088000000000000", "privateKey": privatePEM, "publicKey": publicPEM,
	})
	if err != nil {
		t.Fatalf("NewAIPay returned error: %v", err)
	}

	values := url.Values{
		"app_id":       {"aipay-app-test"},
		"seller_id":    {"2088000000000000"},
		"out_trade_no": {"sub2_aipay_1001"},
		"trade_no":     {"2026121700001001"},
		"trade_status": {string(alipay.TradeStatusSuccess)},
		"total_amount": {"10.00"},
	}
	signer := nsign.New(
		nsign.WithMethod(nsign.NewRSAMethod(crypto.SHA256, privateKey, &privateKey.PublicKey)),
		nsign.WithEncoder(alipay.Encoder{}),
	)
	signature, err := signer.SignValues(values)
	if err != nil {
		t.Fatalf("sign notification: %v", err)
	}
	values.Set("sign_type", "RSA2")
	values.Set("sign", base64.StdEncoding.EncodeToString(signature))

	notification, err := provider.VerifyNotification(context.Background(), values.Encode(), nil)
	if err != nil {
		t.Fatalf("VerifyNotification rejected a signed notification: %v", err)
	}
	if notification.OrderID != "sub2_aipay_1001" || notification.TradeNo != "2026121700001001" || notification.Amount != 10 || notification.Status != payment.ProviderStatusSuccess {
		t.Fatalf("unexpected verified notification: %+v", notification)
	}

	for key, bad := range map[string]string{"app_id": "wrong", "seller_id": "2088111111111111", "trade_no": "", "out_trade_no": "", "total_amount": "10.001", "refund_fee": "1.00"} {
		broken, _ := url.ParseQuery(values.Encode())
		broken.Del("sign")
		broken.Del("sign_type")
		broken.Set(key, bad)
		sig, e := signer.SignValues(broken)
		if e != nil {
			t.Fatal(e)
		}
		broken.Set("sign_type", "RSA2")
		broken.Set("sign", base64.StdEncoding.EncodeToString(sig))
		if _, e := provider.VerifyNotification(context.Background(), broken.Encode(), nil); e == nil {
			t.Errorf("accepted incorrect %s", key)
		}
	}
	for _, mobile := range []bool{false, true} {
		res, e := provider.CreatePayment(context.Background(), payment.CreatePaymentRequest{OrderID: "S2TEST01", Amount: "0.01", PaymentType: "aipay", Subject: "test", IsMobile: mobile, AlipayMobilePrecreate: true})
		if e != nil {
			t.Fatal(e)
		}
		u, e := url.Parse(res.PayURL)
		if e != nil || u.Query().Get("method") != "alipay.trade.page.pay" || u.Query().Get("sign_type") != "RSA2" || res.QRCode != "" {
			t.Fatal("unexpected checkout")
		}
	}
	tampered := values
	tampered.Set("total_amount", "0.01")
	if _, err := provider.VerifyNotification(context.Background(), tampered.Encode(), nil); err == nil {
		t.Fatal("VerifyNotification accepted a notification with a tampered amount")
	}

	if provider.ProviderKey() != payment.TypeAIPay {
		t.Fatalf("provider identity changed after verification: %s", provider.ProviderKey())
	}
}

func mustMarshalPublicKey(t *testing.T, publicKey *rsa.PublicKey) []byte {
	t.Helper()
	encoded, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return encoded
}

func TestCreateProviderSupportsAIPay(t *testing.T) {
	provider, err := CreateProvider(payment.TypeAIPay, "aipay-1", map[string]string{
		"appId":      "app-test",
		"privateKey": "private-test",
	})
	if err != nil {
		t.Fatalf("CreateProvider returned error: %v", err)
	}
	if provider.ProviderKey() != payment.TypeAIPay {
		t.Fatalf("ProviderKey() = %q, want %q", provider.ProviderKey(), payment.TypeAIPay)
	}
}

func TestNewAIPayRequiresAlipayCredentials(t *testing.T) {
	if _, err := NewAIPay("aipay-1", map[string]string{"appId": "app-test"}); err == nil {
		t.Fatal("expected missing private key to be rejected")
	}
}

func TestAIPayQueryStrict(t *testing.T) {
	a, e := NewAIPay("1", map[string]string{"appId": "test", "sellerId": "2088000000000000", "privateKey": "dummy"})
	if e != nil {
		t.Fatal(e)
	}
	good := alipay.TradeQueryRsp{Error: alipay.Error{Code: alipay.CodeSuccess}, TradeNo: "gateway-1", OutTradeNo: "local-1", TotalAmount: "0.01", TradeStatus: alipay.TradeStatusSuccess}
	resp, e := a.queryResult("local-1", &good)
	if e != nil || resp.Status != payment.ProviderStatusPaid || resp.Amount != 0.01 {
		t.Fatalf("expected valid cent: %v", e)
	}
	for _, change := range []func(*alipay.TradeQueryRsp){
		func(r *alipay.TradeQueryRsp) { r.OutTradeNo = "other" },
		func(r *alipay.TradeQueryRsp) { r.TradeNo = "" },
		func(r *alipay.TradeQueryRsp) { r.TotalAmount = ""; r.BuyerPayAmount = "0.01" },
		func(r *alipay.TradeQueryRsp) { r.TotalAmount = "1e-2" },
		func(r *alipay.TradeQueryRsp) { r.TransCurrency = "USD" },
		func(r *alipay.TradeQueryRsp) { r.Code = "40004" },
		func(r *alipay.TradeQueryRsp) { r.TradeStatus = "UNKNOWN" },
	} {
		bad := good
		change(&bad)
		if _, e := a.queryResult("local-1", &bad); e == nil {
			t.Error("accepted invalid query response")
		}
	}
	missing := &alipay.TradeQueryRsp{Error: alipay.Error{Code: "40004", SubCode: alipayErrTradeNotExist}}
	if r, e := a.queryResult("local-1", missing); e != nil || r.Status != payment.ProviderStatusPending {
		t.Error("absent trade should remain pending")
	}
}
