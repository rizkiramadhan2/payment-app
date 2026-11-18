package handlers

import "testing"

func TestBinderPayAcknowledgement(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantCode    string
		wantMessage string
	}{
		{
			name:        "VA acknowledgement",
			body:        `{"trxId":"TRX-VA-123","paymentRequestId":"request-1"}`,
			wantCode:    "2002500",
			wantMessage: "Successful",
		},
		{
			name:        "QRIS acknowledgement",
			body:        `{"originalPartnerReferenceNo":"TRX-QRIS-123","latestTransactionStatus":"00"}`,
			wantCode:    "2005200",
			wantMessage: "success",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, message := binderPayAcknowledgement([]byte(test.body))
			if code != test.wantCode || message != test.wantMessage {
				t.Fatalf("binderPayAcknowledgement() = (%q, %q), want (%q, %q)", code, message, test.wantCode, test.wantMessage)
			}
		})
	}
}
