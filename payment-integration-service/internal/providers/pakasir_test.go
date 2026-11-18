package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	entity "github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
)

func TestPakasirCreatePaymentRetriesTransientServerError(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := atomic.AddInt32(&attempts, 1)
		if got := r.Header.Get("X-Api-Key"); got != "server-key" {
			t.Fatalf("unexpected API key: %q", got)
		}
		if r.URL.Path != "/create-transaction/project-key/INV-1" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if attempt < 3 {
			http.Error(w, `{"message":"temporary upstream error"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"txn_id":        "provider-123",
			"qr_string":     "000201010212...",
			"total_payment": 10000,
			"expired_at":    "2026-11-18T15:00:00+07:00",
		})
	}))
	defer server.Close()

	provider := NewProviderPakasir("server-key", server.URL, "project-key")
	resp, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
		TrxID: "TRX-1", OrderID: "INV-1", Amount: 10000, Method: "qris",
	})
	if err != nil {
		t.Fatalf("CreatePayment returned error: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}
	if resp == nil || resp.PaymentURL == "" {
		t.Fatalf("expected payment URL, got %#v", resp)
	}
}

func TestPakasirCreatePaymentReturnsErrorAfterServerErrors(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		http.Error(w, `{"message":"still failing"}`, http.StatusInternalServerError)
	}))
	defer server.Close()

	provider := NewProviderPakasir("server-key", server.URL, "project-key")
	resp, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
		TrxID: "TRX-2", OrderID: "INV-2", Amount: 10000, Method: "qris",
	})
	if err == nil {
		t.Fatalf("expected an upstream error, got response %#v", resp)
	}
	if got := atomic.LoadInt32(&attempts); got != pakasirCreateMaxAttempts {
		t.Fatalf("expected %d attempts, got %d", pakasirCreateMaxAttempts, got)
	}
}

func TestPakasirCreatePaymentDoesNotRetryClientError(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		http.Error(w, `{"message":"bad request"}`, http.StatusBadRequest)
	}))
	defer server.Close()

	provider := NewProviderPakasir("server-key", server.URL, "project-key")
	_, err := provider.CreatePayment(context.Background(), entity.CreatePaymentRequest{
		TrxID: "TRX-3", OrderID: "INV-3", Amount: 10000, Method: "qris",
	})
	if err == nil {
		t.Fatal("expected an upstream error")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("expected no retry for HTTP 400, got %d attempts", got)
	}
}
