package providers

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	entity "github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
)

func TestConvertStaticQRISToDynamic(t *testing.T) {
	staticWithoutCRC := "0002010102115204000053033605802ID5904TEST6007JAKARTA"
	static := staticWithoutCRC + "6304" + strings.ToUpper(formatCRC(qrisCRC16([]byte(staticWithoutCRC+"6304"))))

	dynamic, err := convertStaticQRISToDynamic(static, 12500)
	if err != nil {
		t.Fatalf("convertStaticQRISToDynamic returned error: %v", err)
	}
	if !strings.Contains(dynamic, "010212") {
		t.Fatalf("dynamic QRIS does not contain dynamic initiation method: %s", dynamic)
	}
	if !strings.Contains(dynamic, "540512500") {
		t.Fatalf("dynamic QRIS does not contain requested amount: %s", dynamic)
	}
	if strings.Count(dynamic, "6304") != 1 {
		t.Fatalf("dynamic QRIS has an invalid CRC field count: %s", dynamic)
	}
	wantCRC := strings.ToUpper(formatCRC(qrisCRC16([]byte(dynamic[:len(dynamic)-4]))))
	if got := dynamic[len(dynamic)-4:]; got != wantCRC {
		t.Fatalf("CRC = %s, want %s", got, wantCRC)
	}
}

func TestProviderGPayCreatePayment(t *testing.T) {
	staticWithoutCRC := "0002010102115204000053033605802ID5904TEST6007JAKARTA"
	static := staticWithoutCRC + "6304" + formatCRC(qrisCRC16([]byte(staticWithoutCRC+"6304")))
	actions := &memoryCallbackActionClient{}
	provider := NewProviderGPay(static, "", "", "", "", "", actions)

	response, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
		TrxID:    "TRX-1",
		OrderID:  "INV-1",
		Amount:   10324,
		Currency: "IDR",
		Method:   "qris",
	})
	if err != nil {
		t.Fatalf("CreatePayment returned error: %v", err)
	}
	if response.Provider != "gpay" || response.ProviderReferenceID != "10324" || response.TotalAmount != 10324 {
		t.Fatalf("unexpected response: %#v", response)
	}
	if actions.action == nil || actions.action.Token == "" {
		t.Fatalf("callback action was not created: %#v", actions.action)
	}
	if actions.action.Payment.TrxID != "TRX-1" {
		t.Fatalf("callback action must retain internal transaction ID: %#v", actions.action)
	}
	if !strings.Contains(response.PaymentURL, "540510324") {
		t.Fatalf("payment URL does not contain amount: %s", response.PaymentURL)
	}
}

func TestProviderGPaySandboxCallbackURLAndOneTimeDelivery(t *testing.T) {
	staticWithoutCRC := "0002010102115204000053033605802ID5904TEST6007JAKARTA"
	static := staticWithoutCRC + "6304" + formatCRC(qrisCRC16([]byte(staticWithoutCRC+"6304")))
	fixedTime := time.Date(2026, time.November, 19, 10, 0, 0, 0, time.UTC)
	var received int
	var provider *ProviderGPay
	callbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read callback body: %v", err)
			return
		}
		verifier := NewProviderGPay("", provider.PublicKey, "", "", "", "", nil)
		verifier.Now = func() time.Time { return fixedTime }
		if _, err := verifier.VerifyAndNormalizeCallback(context.Background(), map[string]string{
			"X-TIMESTAMP": r.Header.Get("X-TIMESTAMP"),
			"X-SIGNATURE": r.Header.Get("X-SIGNATURE"),
		}, body); err != nil {
			t.Errorf("sandbox callback failed normal signature verification: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer callbackServer.Close()

	actions := &memoryCallbackActionClient{callbackURL: callbackServer.URL}
	provider = NewProviderGPay(static, "", "", "https://sandbox.example", "", "", actions)
	if err := provider.ConfigureSandbox(); err != nil {
		t.Fatalf("ConfigureSandbox: %v", err)
	}
	provider.Now = func() time.Time { return fixedTime }
	response, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
		TrxID: "TRX-sandbox", OrderID: "INV-1", Amount: 10324, Currency: "IDR", Method: "qris",
	})
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	parsed, err := url.Parse(response.CallbackURL)
	if err != nil {
		t.Fatalf("parse callback URL: %v", err)
	}
	if parsed.Scheme != "https" || parsed.Host != "sandbox.example" || parsed.Path != "/v1/gpay/sandbox/callbacks/"+actions.action.Token+"/10324" {
		t.Fatalf("unexpected sandbox callback URL: %q", response.CallbackURL)
	}
	if _, err := provider.SendManualCallback(context.Background(), actions.action.Token, "10325"); err == nil {
		t.Fatal("wrong nominal should be rejected")
	}
	if actions.action.Consumed {
		t.Fatal("wrong nominal consumed action token")
	}
	first, err := provider.SendManualCallback(context.Background(), actions.action.Token, "10324")
	if err != nil || first == nil || !first.Sent {
		t.Fatalf("first sandbox callback: result=%#v error=%v", first, err)
	}
	second, err := provider.SendManualCallback(context.Background(), actions.action.Token, "10324")
	if err != nil || second == nil || !second.AlreadyUsed {
		t.Fatalf("reused sandbox callback: result=%#v error=%v", second, err)
	}
	if received != 1 {
		t.Fatalf("callback delivered %d times, want 1", received)
	}
}

func TestProviderGPayVerifyAndNormalizeCallback(t *testing.T) {
	privateKey, privatePEM, publicPEM := generateGPayTestKey(t)
	fixedTime := time.Date(2026, time.November, 19, 10, 0, 0, 0, time.UTC)
	provider := NewProviderGPay("", publicPEM, privatePEM, "", "", "", nil)
	provider.Now = func() time.Time { return fixedTime }
	body := []byte(`{"trx_id":"10324","order_id":"INV-1","provider_reference_id":"10324","method":"qris","status":"completed","amount":10324,"currency":"IDR","paid_at":"2026-11-19T10:00:00Z"}`)
	timestamp := fixedTime.Format(time.RFC3339Nano)
	digest := gpayDigest(timestamp, body)
	signature, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign callback: %v", err)
	}

	callback, err := provider.VerifyAndNormalizeCallback(context.Background(), map[string]string{
		"X-Timestamp": timestamp,
		"X-Signature": base64.StdEncoding.EncodeToString(signature),
	}, body)
	if err != nil {
		t.Fatalf("VerifyAndNormalizeCallback returned error: %v", err)
	}
	if callback.TrxID != "10324" || callback.Status != StatusPaid || callback.Amount != 10324 {
		t.Fatalf("unexpected callback: %#v", callback)
	}

	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-2] = 'X'
	if _, err := provider.VerifyAndNormalizeCallback(context.Background(), map[string]string{
		"X-Timestamp": timestamp,
		"X-Signature": base64.StdEncoding.EncodeToString(signature),
	}, tampered); err == nil {
		t.Fatal("expected tampered callback to be rejected")
	}

	invalidReference := []byte(`{"trx_id":"TRX-1","amount":10324,"currency":"IDR","status":"completed"}`)
	invalidSignature, err := signGPayCallback(privatePEM, timestamp, invalidReference)
	if err != nil {
		t.Fatalf("sign invalid-reference callback: %v", err)
	}
	if _, err := provider.VerifyAndNormalizeCallback(context.Background(), map[string]string{
		"X-Timestamp": timestamp,
		"X-Signature": invalidSignature,
	}, invalidReference); err == nil {
		t.Fatal("expected signed callback with non-nominal trx_id to be rejected")
	}
}

func TestProviderGPaySendManualCallbackOnlyOnce(t *testing.T) {
	_, privatePEM, publicPEM := generateGPayTestKey(t)
	fixedTime := time.Date(2026, time.November, 19, 10, 0, 0, 0, time.UTC)
	var received int
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		received++
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read callback: %v", err)
		}
		provider := NewProviderGPay("", publicPEM, "", "", "", "", nil)
		provider.Now = func() time.Time { return fixedTime }
		if _, err := provider.VerifyAndNormalizeCallback(context.Background(), map[string]string{
			"X-TIMESTAMP": request.Header.Get("X-TIMESTAMP"),
			"X-SIGNATURE": request.Header.Get("X-SIGNATURE"),
		}, body); err != nil {
			t.Errorf("invalid delivered callback: %v", err)
		}
		response.WriteHeader(http.StatusOK)
		_, _ = response.Write([]byte(`{"message":"callback processed"}`))
	}))
	defer server.Close()

	actions := &memoryCallbackActionClient{callbackURL: server.URL, action: &CallbackAction{
		Token: "one-time-token",
		Payment: CallbackActionPayment{
			TrxID:               "TRX-1",
			OrderID:             "INV-1",
			Provider:            "gpay",
			ProviderReferenceID: "10324",
			Method:              "qris",
			Status:              StatusPending,
			Amount:              10324,
			Currency:            "IDR",
		},
	}}
	provider := NewProviderGPay("", publicPEM, privatePEM, "", "", "", actions)
	provider.Now = func() time.Time { return fixedTime }

	first, err := provider.SendManualCallback(context.Background(), "one-time-token")
	if err != nil || !first.Sent {
		t.Fatalf("first SendManualCallback = %#v, %v", first, err)
	}
	second, err := provider.SendManualCallback(context.Background(), "one-time-token")
	if err != nil || !second.AlreadyUsed {
		t.Fatalf("second SendManualCallback = %#v, %v", second, err)
	}
	if received != 1 {
		t.Fatalf("callback requests = %d, want 1", received)
	}
}

func TestGPayDigestUsesTimestampColonRawBody(t *testing.T) {
	body := []byte(`{"amount":10000}`)
	got := gpayDigest("2026-11-19T10:00:00Z", body)
	want := sha256.Sum256([]byte("2026-11-19T10:00:00Z:" + string(body)))
	if got != want {
		t.Fatalf("digest mismatch")
	}
}

func generateGPayTestKey(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return privateKey,
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
}

func formatCRC(value uint16) string {
	const hex = "0123456789ABCDEF"
	return string([]byte{hex[value>>12], hex[(value>>8)&15], hex[(value>>4)&15], hex[value&15]})
}

type memoryCallbackActionClient struct {
	mu          sync.Mutex
	callbackURL string
	action      *CallbackAction
}

func (c *memoryCallbackActionClient) Create(_ context.Context, token, trxID string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.action != nil {
		return c.action.Token, false, nil
	}
	c.action = &CallbackAction{
		Token: token,
		Payment: CallbackActionPayment{
			TrxID:               trxID,
			OrderID:             "INV-1",
			Provider:            "gpay",
			ProviderReferenceID: trxID,
			Method:              "qris",
			Status:              StatusPending,
			Amount:              10324,
			Currency:            "IDR",
		},
	}
	return token, true, nil
}

func (c *memoryCallbackActionClient) Get(_ context.Context, token string) (*CallbackAction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.action == nil || c.action.Token != token {
		return nil, ErrCallbackActionNotFound
	}
	copy := *c.action
	return &copy, nil
}

func (c *memoryCallbackActionClient) Claim(_ context.Context, token string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.action == nil || c.action.Token != token {
		return false, ErrCallbackActionNotFound
	}
	if c.action.Consumed {
		return false, nil
	}
	c.action.Consumed = true
	return true, nil
}

func (c *memoryCallbackActionClient) CallbackURL(_ string) (string, error) {
	if c.callbackURL == "" {
		return "", errors.New("callback URL is not configured")
	}
	return c.callbackURL, nil
}
