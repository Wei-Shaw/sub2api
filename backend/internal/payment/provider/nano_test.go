//go:build unit

package provider

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/blake2b"
)

// 公开的 Natrium 捐赠地址，仅用于校验和测试，不涉及任何私钥。
const nanoTestAddress = "nano_1natrium1o3z5519ifou7xii8crpxpk8y65qmkih8e8bpsjri651oza8imdd"

// nanoTestEncodeAddress 按 Nano 地址规则编码公钥，用于构造测试地址。
func nanoTestEncodeAddress(pub []byte) string {
	h, _ := blake2b.New(5, nil)
	h.Write(pub)
	sum := h.Sum(nil)
	check := make([]byte, 5)
	for i := range sum {
		check[i] = sum[4-i]
	}
	enc := func(b []byte, chars int) string {
		v := new(big.Int).SetBytes(b)
		out := make([]byte, chars)
		mask := big.NewInt(31)
		for i := chars - 1; i >= 0; i-- {
			out[i] = nanoAddressAlphabet[new(big.Int).And(v, mask).Int64()]
			v.Rsh(v, 5)
		}
		return string(out)
	}
	return "nano_" + enc(pub, 52) + enc(check, 8)
}

func nanoTestConfig(nodeURL string) map[string]string {
	return map[string]string{
		"address":          nanoTestAddress,
		"nodeUrl":          nodeURL,
		"xnoPerUnit":       "0.5",
		"allowPrivateNode": "true",
	}
}

func TestNormalizeNanoAddress(t *testing.T) {
	t.Parallel()

	pub := make([]byte, 32)
	for i := range pub {
		pub[i] = byte(i * 7)
	}
	generated := nanoTestEncodeAddress(pub)
	badChecksum := generated[:len(generated)-1] + "1"
	if strings.HasSuffix(generated, "1") {
		badChecksum = generated[:len(generated)-1] + "3"
	}

	tests := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "known address", in: nanoTestAddress, want: nanoTestAddress},
		{name: "generated address", in: generated, want: generated},
		{name: "xrb prefix normalized", in: "xrb_" + strings.TrimPrefix(generated, "nano_"), want: generated},
		{name: "uppercase trimmed", in: "  " + strings.ToUpper(nanoTestAddress) + " ", want: nanoTestAddress},
		{name: "bad checksum", in: badChecksum, wantErr: "checksum"},
		{name: "bad prefix", in: "ban_" + strings.TrimPrefix(generated, "nano_"), wantErr: "nano_ or xrb_"},
		{name: "short", in: generated[:len(generated)-1], wantErr: "length"},
		{name: "invalid char", in: generated[:10] + "0" + generated[11:], wantErr: "invalid"},
		{name: "invalid leading char", in: "nano_5" + generated[6:], wantErr: "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeNanoAddress(tt.in)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestNewNanoValidatesConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(map[string]string)
		wantErr string
	}{
		{name: "missing address", mutate: func(c map[string]string) { delete(c, "address") }, wantErr: "address"},
		{name: "missing nodeUrl", mutate: func(c map[string]string) { delete(c, "nodeUrl") }, wantErr: "nodeUrl"},
		{name: "missing rate", mutate: func(c map[string]string) { delete(c, "xnoPerUnit") }, wantErr: "xnoPerUnit"},
		{name: "zero rate", mutate: func(c map[string]string) { c["xnoPerUnit"] = "0" }, wantErr: "xnoPerUnit"},
		{name: "negative rate", mutate: func(c map[string]string) { c["xnoPerUnit"] = "-1" }, wantErr: "xnoPerUnit"},
		{name: "non http node", mutate: func(c map[string]string) { c["nodeUrl"] = "ftp://node.example.com" }, wantErr: "HTTP(S)"},
		{name: "node with credentials", mutate: func(c map[string]string) { c["nodeUrl"] = "https://u:p@node.example.com" }, wantErr: "credentials"},
		{name: "loopback node", mutate: func(c map[string]string) { c["nodeUrl"] = "http://127.0.0.1:7076"; delete(c, "allowPrivateNode") }, wantErr: "allowPrivateNode"},
		{name: "localhost node", mutate: func(c map[string]string) { c["nodeUrl"] = "http://localhost:7076"; delete(c, "allowPrivateNode") }, wantErr: "allowPrivateNode"},
		{name: "private node", mutate: func(c map[string]string) { c["nodeUrl"] = "http://10.1.2.3:7076"; delete(c, "allowPrivateNode") }, wantErr: "allowPrivateNode"},
		{name: "link-local node", mutate: func(c map[string]string) { c["nodeUrl"] = "http://169.254.169.254/"; delete(c, "allowPrivateNode") }, wantErr: "allowPrivateNode"},
		{name: "ipv6 loopback node", mutate: func(c map[string]string) { c["nodeUrl"] = "http://[::1]:7076"; delete(c, "allowPrivateNode") }, wantErr: "allowPrivateNode"},
		{name: "private node opted in", mutate: func(c map[string]string) { c["nodeUrl"] = "http://10.1.2.3:7076" }},
		{name: "public node", mutate: func(c map[string]string) {
			c["nodeUrl"] = "https://node.example.com/rpc"
			delete(c, "allowPrivateNode")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := nanoTestConfig("http://10.0.0.1:7076")
			tt.mutate(cfg)
			prov, err := NewNano("1", cfg)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, payment.TypeNano, prov.ProviderKey())
			require.Equal(t, []payment.PaymentType{payment.TypeNano}, prov.SupportedTypes())
		})
	}
}

func TestNanoQuoteRaw(t *testing.T) {
	t.Parallel()

	gran := new(big.Int).Exp(big.NewInt(10), big.NewInt(24), nil)
	tests := []struct {
		name    string
		amount  string
		rate    string
		base    string
		wantErr bool
	}{
		{name: "10 units at 0.5", amount: "10", rate: "0.5", base: "5000000000000000000000000000000"},
		{name: "fractional", amount: "1.23", rate: "0.1", base: "123000000000000000000000000000"},
		{name: "truncated to 1e-6 XNO", amount: "1", rate: "0.0000012345", base: "1000000000000000000000000"},
		{name: "below minimum", amount: "0.01", rate: "0.00001", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			amount, _ := new(big.Rat).SetString(tt.amount)
			rate, _ := new(big.Rat).SetString(tt.rate)
			raw, err := nanoQuoteRaw(amount, rate, "1", "order-1")
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			base, _ := new(big.Int).SetString(tt.base, 10)
			offset := new(big.Int).Sub(raw, base)
			require.Equal(t, 1, offset.Sign(), "offset must be positive")
			require.Equal(t, -1, offset.Cmp(gran), "offset must stay below quote granularity")
			require.Equal(t, nanoOrderOffset("1", "order-1"), offset)
		})
	}
}

func TestNanoOrderOffsetUniquePerOrder(t *testing.T) {
	t.Parallel()

	seen := map[string]string{}
	for i := 0; i < 2000; i++ {
		id := "order-" + big.NewInt(int64(i)).String()
		off := nanoOrderOffset("1", id).String()
		prev, dup := seen[off]
		require.False(t, dup, "offset collision between %s and %s", prev, id)
		seen[off] = id
	}
	require.Equal(t, nanoOrderOffset("1", "a"), nanoOrderOffset("1", "a"))
	require.NotEqual(t, nanoOrderOffset("1", "a"), nanoOrderOffset("2", "a"))
	// 长度前缀保证 ("1","23") 与 ("12","3") 不同。
	require.NotEqual(t, nanoOrderOffset("1", "23"), nanoOrderOffset("12", "3"))
}

func TestNanoCreatePayment(t *testing.T) {
	t.Parallel()

	prov, err := NewNano("1", nanoTestConfig("http://10.0.0.1:7076"))
	require.NoError(t, err)

	resp1, err := prov.CreatePayment(context.Background(), payment.CreatePaymentRequest{OrderID: "sub2_1", Amount: "10.00"})
	require.NoError(t, err)
	resp2, err := prov.CreatePayment(context.Background(), payment.CreatePaymentRequest{OrderID: "sub2_2", Amount: "10.00"})
	require.NoError(t, err)
	again, err := prov.CreatePayment(context.Background(), payment.CreatePaymentRequest{OrderID: "sub2_1", Amount: "10.00"})
	require.NoError(t, err)

	require.NotEqual(t, resp1.TradeNo, resp2.TradeNo)
	require.Equal(t, resp1.TradeNo, again.TradeNo)
	require.Equal(t, resp1.PayURL, resp1.QRCode)
	require.Equal(t, payment.CreatePaymentResultOrderCreated, resp1.ResultType)

	raw, fiat, err := parseNanoTradeNo(resp1.TradeNo)
	require.NoError(t, err)
	require.Equal(t, 10.0, fiat)
	// 10 × 0.5 = 5 XNO；偏移量只落在 10^-6 XNO 以下。
	quoteMicroXNO := new(big.Int).Quo(raw, new(big.Int).Exp(big.NewInt(10), big.NewInt(24), nil))
	require.Equal(t, "5000000", quoteMicroXNO.String())
	require.Equal(t, nanoOrderOffset("1", "sub2_1"), new(big.Int).Mod(raw, big.NewInt(1_000_000_000_000)))
	require.Equal(t, "nano:"+nanoTestAddress+"?amount="+raw.String(), resp1.PayURL)

	for _, bad := range []payment.CreatePaymentRequest{
		{OrderID: "", Amount: "1"},
		{OrderID: "x", Amount: "abc"},
		{OrderID: "x", Amount: "-1"},
		{OrderID: "x", Amount: "0"},
	} {
		_, err := prov.CreatePayment(context.Background(), bad)
		require.Error(t, err)
	}
}

type nanoFakeNode struct {
	receivable string
	history    string
	actions    []string
}

func (f *nanoFakeNode) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]string
		require.NoError(t, json.Unmarshal(body, &req))
		require.Equal(t, nanoTestAddress, req["account"])
		f.actions = append(f.actions, req["action"])
		w.Header().Set("Content-Type", "application/json")
		switch req["action"] {
		case "receivable":
			require.Equal(t, "true", req["source"])
			_, _ = io.WriteString(w, f.receivable)
		case "account_history":
			_, _ = io.WriteString(w, f.history)
		default:
			t.Errorf("unexpected rpc action %q", req["action"])
		}
	}
}

func TestNanoQueryOrder(t *testing.T) {
	t.Parallel()

	const hashA = "A1B2C3D4E5F60718293A4B5C6D7E8F90A1B2C3D4E5F60718293A4B5C6D7E8F90"
	const hashB = "0000000000000000000000000000000000000000000000000000000000000ABC"
	ref := "xno:5000000000000000000000123456:10.00000000"
	exact := "5000000000000000000000123456"
	under := "5000000000000000000000123455"
	over := "5000000000000000000000123457"

	tests := []struct {
		name       string
		receivable string
		history    string
		wantStatus string
		wantHash   string
		wantErr    string
	}{
		{
			name:       "paid via receivable",
			receivable: `{"blocks":{"` + hashA + `":{"amount":"` + exact + `","source":"nano_1sender"}}}`,
			wantStatus: payment.ProviderStatusPaid,
			wantHash:   hashA,
		},
		{
			name:       "paid via history",
			receivable: `{"blocks":""}`,
			history:    `{"account":"x","history":[{"type":"send","amount":"` + exact + `","hash":"` + hashA + `"},{"type":"receive","amount":"` + exact + `","hash":"` + hashB + `","confirmed":"true"}]}`,
			wantStatus: payment.ProviderStatusPaid,
			wantHash:   hashB,
		},
		{
			name:       "underpaid",
			receivable: `{"blocks":{"` + hashA + `":{"amount":"` + under + `","source":"nano_1sender"}}}`,
			history:    `{"history":[{"type":"receive","amount":"` + under + `","hash":"` + hashB + `","confirmed":"true"}]}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "overpaid is not exact match",
			receivable: `{"blocks":{"` + hashA + `":{"amount":"` + over + `","source":"nano_1sender"}}}`,
			history:    `{"history":""}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "wrong amount",
			receivable: `{"blocks":{"` + hashA + `":{"amount":"1000","source":"nano_1sender"}}}`,
			history:    `{"history":[{"type":"receive","amount":"1000","hash":"` + hashB + `"}]}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "unconfirmed receive ignored",
			receivable: `{"blocks":""}`,
			history:    `{"history":[{"type":"receive","amount":"` + exact + `","hash":"` + hashB + `","confirmed":"false"}]}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "receive without confirmed field ignored",
			receivable: `{"blocks":""}`,
			history:    `{"history":[{"type":"receive","amount":"` + exact + `","hash":"` + hashB + `"}]}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "no block",
			receivable: `{"blocks":""}`,
			history:    `{"history":""}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "unopened account",
			receivable: `{"blocks":""}`,
			history:    `{"error":"Account not found"}`,
			wantStatus: payment.ProviderStatusPending,
		},
		{
			name:       "node error",
			receivable: `{"error":"Bad account number"}`,
			wantErr:    "Bad account number",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &nanoFakeNode{receivable: tt.receivable, history: tt.history}
			server := httptest.NewServer(node.handler(t))
			defer server.Close()

			prov, err := NewNano("1", nanoTestConfig(server.URL))
			require.NoError(t, err)
			resp, err := prov.QueryOrder(context.Background(), ref)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantStatus, resp.Status)
			if tt.wantStatus == payment.ProviderStatusPaid {
				require.Equal(t, tt.wantHash, resp.TradeNo)
				require.Equal(t, 10.0, resp.Amount)
				require.Equal(t, tt.wantHash, resp.Metadata["block_hash"])
				require.Equal(t, exact, resp.Metadata["amount_raw"])
			} else {
				require.Zero(t, resp.Amount)
			}
		})
	}
}

func TestNanoQueryOrderRejectsMalformedReference(t *testing.T) {
	t.Parallel()

	prov, err := NewNano("1", nanoTestConfig("http://10.0.0.1:7076"))
	require.NoError(t, err)
	for _, ref := range []string{
		"",
		"A1B2C3D4E5F60718293A4B5C6D7E8F90A1B2C3D4E5F60718293A4B5C6D7E8F90",
		"xno:abc:10",
		"xno:-5:10",
		"xno:5:0",
		"xno:5",
		"xno:5:10:extra",
	} {
		_, err := prov.QueryOrder(context.Background(), ref)
		require.Error(t, err, ref)
	}
}

func TestNanoNodeGuard(t *testing.T) {
	t.Parallel()

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = io.WriteString(w, `{"blocks":""}`)
	}))
	defer server.Close()

	// 未开启 allowPrivateNode 时，即使绕过配置校验，连接阶段也会拒绝回环地址。
	prov, err := NewNano("1", nanoTestConfig(server.URL))
	require.NoError(t, err)
	prov.httpClient = newNanoHTTPClient(false)
	_, err = prov.QueryOrder(context.Background(), "xno:5:10")
	require.ErrorContains(t, err, "allowPrivateNode")
	require.Zero(t, hits)

	for _, ip := range []string{"127.0.0.1", "10.0.0.8", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fe80::1", "fd00::1"} {
		require.True(t, isNanoForbiddenIP(parseTestIP(t, ip)), ip)
	}
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2606:4700::1111"} {
		require.False(t, isNanoForbiddenIP(parseTestIP(t, ip)), ip)
	}
}

func TestNanoNodeRedirectNotFollowed(t *testing.T) {
	t.Parallel()

	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits++
		_, _ = io.WriteString(w, `{"blocks":""}`)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	prov, err := NewNano("1", nanoTestConfig(redirector.URL))
	require.NoError(t, err)
	_, err = prov.QueryOrder(context.Background(), "xno:5:10")
	require.ErrorContains(t, err, "redirects are not followed")
	require.Zero(t, targetHits)
}

func TestNanoNotificationAndRefundUnsupported(t *testing.T) {
	t.Parallel()

	prov, err := NewNano("1", nanoTestConfig("http://10.0.0.1:7076"))
	require.NoError(t, err)

	n, err := prov.VerifyNotification(context.Background(), `{"out_trade_no":"sub2_1","status":"paid"}`, map[string]string{})
	require.Error(t, err)
	require.Nil(t, n)

	r, err := prov.Refund(context.Background(), payment.RefundRequest{TradeNo: "xno:5:10", OrderID: "sub2_1", Amount: "10.00"})
	require.ErrorContains(t, err, "not supported")
	require.Nil(t, r)

	_, isRefundQuery := any(prov).(payment.RefundQueryProvider)
	require.False(t, isRefundQuery)
	_, isConfirmer := any(prov).(payment.NotificationConfirmer)
	require.False(t, isConfirmer)
}

func TestCreateProviderNano(t *testing.T) {
	t.Parallel()

	prov, err := CreateProvider(payment.TypeNano, "1", nanoTestConfig("http://10.0.0.1:7076"))
	require.NoError(t, err)
	require.Equal(t, payment.TypeNano, prov.ProviderKey())
	require.Equal(t, payment.TypeNano, payment.GetBasePaymentType(payment.TypeNano))

	_, err = CreateProvider(payment.TypeNano, "1", map[string]string{"address": nanoTestAddress})
	require.Error(t, err)
}

func parseTestIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	require.NotNil(t, ip, s)
	return ip
}
