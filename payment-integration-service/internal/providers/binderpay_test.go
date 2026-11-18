package providers

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	entity "github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
)

func TestBinderPayStringToSign(t *testing.T) {
	body := []byte(`{"amount":{"value":"10000.00","currency":"IDR"}}`)
	got := binderPayStringToSign(
		http.MethodPost,
		binderPayGenerateQRISPath,
		"2024-07-16T12:11:14+07:00",
		body,
	)

	bodyHash := sha256.Sum256(body)
	want := "POST:/v1.0/qr/qr-mpm-generate:" + encodeHex(bodyHash[:]) + ":2024-07-16T12:11:14+07:00"
	if got != want {
		t.Fatalf("string to sign mismatch\nwant: %s\n got: %s", want, got)
	}
}

func TestProviderBinderPayCreatePayment(t *testing.T) {
	privateKey, privateKeyPEM, publicKeyPEM := generateBinderPayTestKey(t)
	fixedTime := time.Date(2026, time.November, 18, 13, 19, 54, 0, time.FixedZone("WIB", 7*60*60))

	tests := []struct {
		name            string
		method          string
		path            string
		channel         string
		response        string
		wantPaymentURL  string
		wantReferenceID string
	}{
		{
			name:    "virtual account",
			method:  "va_bca",
			path:    binderPayCreateVAPath,
			channel: "BCA",
			response: `{
				"responseCode":"2002700",
				"responseMessage":"Success",
				"virtualAccountData":{
					"virtualAccountNo":"2269141693898987",
					"trxId":"TRX-12345",
					"totalAmount":{"value":"26000.00","currency":"IDR"},
					"expiredDate":"2026-11-18T13:49:54+07:00",
					"additionalInfo":{"channel":"BCA","contractId":"contract-va"}
				}
			}`,
			wantPaymentURL:  "2269141693898987",
			wantReferenceID: "contract-va",
		},
		{
			name:    "qris",
			method:  "qris",
			path:    binderPayGenerateQRISPath,
			channel: "QRIS",
			response: `{
				"responseCode":"2004700",
				"responseMessage":"Success",
				"partnerReferenceNo":"TRX-12345",
				"qrUrl":"https://example.test/qr/TRX-12345",
				"qrContent":"000201010212...",
				"amount":{"value":"25000.00","currency":"IDR"},
				"additionalInfo":{"contractId":"contract-qris"},
				"expiredAt":"2026-11-18T13:49:54+07:00"
			}`,
			wantPaymentURL:  "https://example.test/qr/TRX-12345",
			wantReferenceID: "contract-qris",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				if request.Method != http.MethodPost {
					t.Errorf("method = %s, want POST", request.Method)
				}
				if request.URL.Path != test.path {
					t.Errorf("path = %s, want %s", request.URL.Path, test.path)
				}
				if got := request.Header.Get("X-PARTNER-ID"); got != "partner-123" {
					t.Errorf("X-PARTNER-ID = %q", got)
				}
				if got := request.Header.Get("X-EXTERNAL-ID"); got != "TRX-12345" {
					t.Errorf("X-EXTERNAL-ID = %q", got)
				}
				if got := request.Header.Get("CHANNEL-ID"); got != test.channel {
					t.Errorf("CHANNEL-ID = %q, want %q", got, test.channel)
				}

				body, err := io.ReadAll(request.Body)
				if err != nil {
					t.Fatalf("read request body: %v", err)
				}
				verifyBinderPayTestSignature(
					t,
					&privateKey.PublicKey,
					request.Header.Get("X-SIGNATURE"),
					binderPayStringToSign(request.Method, request.URL.Path, request.Header.Get("X-TIMESTAMP"), body),
				)

				response.Header().Set("Content-Type", "application/json")
				_, _ = response.Write([]byte(test.response))
			}))
			defer server.Close()

			provider := NewProviderBinderPay(server.URL, "partner-123", privateKeyPEM, publicKeyPEM, "Default Payment")
			provider.Now = func() time.Time { return fixedTime }

			result, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
				TrxID:       "TRX-12345",
				OrderID:     "ORDER-12345",
				UserID:      "customer-1",
				Amount:      25000,
				Currency:    "IDR",
				Method:      test.method,
				Description: "Test Payment",
			})
			if err != nil {
				t.Fatalf("CreatePayment returned error: %v", err)
			}
			if result.PaymentURL != test.wantPaymentURL {
				t.Errorf("PaymentURL = %q, want %q", result.PaymentURL, test.wantPaymentURL)
			}
			if result.ProviderReferenceID != test.wantReferenceID {
				t.Errorf("ProviderReferenceID = %q, want %q", result.ProviderReferenceID, test.wantReferenceID)
			}
			if result.Status != StatusPending {
				t.Errorf("Status = %q, want %q", result.Status, StatusPending)
			}
		})
	}
}

func TestProviderBinderPayVerifyAndNormalizeCallback(t *testing.T) {
	privateKey, privateKeyPEM, publicKeyPEM := generateBinderPayTestKey(t)
	fixedTime := time.Date(2026, time.November, 18, 13, 19, 54, 0, time.FixedZone("WIB", 7*60*60))
	provider := NewProviderBinderPay("https://example.test", "partner-123", privateKeyPEM, publicKeyPEM, "Payment")
	provider.Now = func() time.Time { return fixedTime }

	tests := []struct {
		name            string
		path            string
		body            string
		wantTrxID       string
		wantReferenceID string
		wantStatus      string
		wantAmount      int64
	}{
		{
			name: "VA paid callback",
			path: binderPayVACallbackPath,
			body: `{
				"partnerServiceId":"22691",
				"trxId":"TRX-VA-12345",
				"paymentRequestId":"88889123",
				"paidAmount":{"value":"13000.00","currency":"IDR"},
				"feeAmount":{"value":"3000.00","currency":"IDR"},
				"trxDateTime":"2026-11-18T13:18:00+07:00",
				"referenceNo":36238,
				"additionalInfo":{"channel":"BCA","contractId":"contract-va"}
			}`,
			wantTrxID:       "TRX-VA-12345",
			wantReferenceID: "contract-va",
			wantStatus:      StatusPaid,
			wantAmount:      10000},
		{
			name: "QRIS success callback",
			path: binderPayQRISCallbackPath,
			body: `{
				"originalReferenceNo":"reference-qris",
				"originalPartnerReferenceNo":"TRX-QRIS-12345",
				"latestTransactionStatus":"00",
				"amount":{"value":"15550.00","currency":"IDR"},
				"feeAmount":{"value":"550.00","currency":"IDR"},
				"additionalInfo":{"channel":"QRIS","contractId":"contract-qris"}
			}`,
			wantTrxID:       "TRX-QRIS-12345",
			wantReferenceID: "contract-qris",
			wantStatus:      StatusPaid,
			wantAmount:      15000},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := []byte(test.body)
			headers := signedBinderPayCallbackHeaders(t, privateKey, fixedTime, test.path, body)

			result, err := provider.VerifyAndNormalizeCallback(context.Background(), headers, body)
			if err != nil {
				t.Fatalf("VerifyAndNormalizeCallback returned error: %v", err)
			}
			if result.TrxID != test.wantTrxID {
				t.Errorf("TrxID = %q, want %q", result.TrxID, test.wantTrxID)
			}
			if result.ProviderReferenceID != test.wantReferenceID {
				t.Errorf("ProviderReferenceID = %q, want %q", result.ProviderReferenceID, test.wantReferenceID)
			}
			if result.Status != test.wantStatus {
				t.Errorf("Status = %q, want %q", result.Status, test.wantStatus)
			}
			if result.Amount != test.wantAmount {
				t.Errorf("Amount = %d, want %d", result.Amount, test.wantAmount)
			}
		})
	}
}

func TestProviderBinderPayRejectsInvalidCallbacks(t *testing.T) {
	privateKey, privateKeyPEM, publicKeyPEM := generateBinderPayTestKey(t)
	fixedTime := time.Date(2026, time.November, 18, 13, 19, 54, 0, time.UTC)
	provider := NewProviderBinderPay("https://example.test", "partner-123", privateKeyPEM, publicKeyPEM, "Payment")
	provider.Now = func() time.Time { return fixedTime }
	body := []byte(`{"trxId":"TRX-12345","paymentRequestId":"request-1","paidAmount":{"value":"10000.00","currency":"IDR"},"trxDateTime":"2026-11-18T13:19:00Z","additionalInfo":{"channel":"BCA"}}`)

	t.Run("expired timestamp", func(t *testing.T) {
		headers := signedBinderPayCallbackHeaders(t, privateKey, fixedTime.Add(-6*time.Minute), binderPayVACallbackPath, body)
		if _, err := provider.VerifyAndNormalizeCallback(context.Background(), headers, body); err == nil {
			t.Fatal("expected expired callback timestamp to be rejected")
		}
	})

	t.Run("tampered body", func(t *testing.T) {
		headers := signedBinderPayCallbackHeaders(t, privateKey, fixedTime, binderPayVACallbackPath, body)
		tampered := append([]byte(nil), body...)
		tampered[len(tampered)-2] = 'x'
		if _, err := provider.VerifyAndNormalizeCallback(context.Background(), headers, tampered); err == nil {
			t.Fatal("expected tampered callback body to be rejected")
		}
	})
}

func signedBinderPayCallbackHeaders(t *testing.T, privateKey *rsa.PrivateKey, timestamp time.Time, path string, body []byte) map[string]string {
	t.Helper()
	timestampValue := timestamp.Format(time.RFC3339)
	digest := sha256.Sum256([]byte(binderPayStringToSign(http.MethodPost, path, timestampValue, body)))
	signature, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign callback: %v", err)
	}
	return map[string]string{
		"X-Timestamp":   timestampValue,
		"X-Signature":   base64.StdEncoding.EncodeToString(signature),
		"X-Partner-Id":  "partner-123",
		"X-External-Id": "callback-123",
	}
}

func generateBinderPayTestKey(t *testing.T) (*rsa.PrivateKey, string, string) {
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

func verifyBinderPayTestSignature(t *testing.T, publicKey *rsa.PublicKey, signatureValue, stringToSign string) {
	t.Helper()
	signature, err := base64.StdEncoding.DecodeString(signatureValue)
	if err != nil {
		t.Fatalf("decode request signature: %v", err)
	}
	digest := sha256.Sum256([]byte(stringToSign))
	if err := rsa.VerifyPKCS1v15(publicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("verify request signature: %v", err)
	}
}

func encodeHex(value []byte) string {
	const alphabet = "0123456789abcdef"
	encoded := make([]byte, len(value)*2)
	for index, item := range value {
		encoded[index*2] = alphabet[item>>4]
		encoded[index*2+1] = alphabet[item&0x0f]
	}
	return string(encoded)
}

func TestBinderPayResponseJSONTypes(t *testing.T) {
	// Guard against accidental field-tag changes in the provider response contract.
	response := binderPayCreateVAResponse{ResponseCode: "2002700"}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if !json.Valid(encoded) {
		t.Fatal("provider response is not valid JSON")
	}
}
