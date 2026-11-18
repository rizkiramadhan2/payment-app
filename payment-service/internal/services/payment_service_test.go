package services

import "testing"

func TestIsAllowedFinalStatusTransition(t *testing.T) {
	tests := []struct {
		name    string
		current string
		new     string
		want    bool
	}{
		{name: "completed can be refunded", current: PaymentStatusPaid, new: PaymentStatusRefunded, want: true},
		{name: "completed cannot fail", current: PaymentStatusPaid, new: PaymentStatusFailed, want: false},
		{name: "failed cannot complete", current: PaymentStatusFailed, new: PaymentStatusPaid, want: false},
		{name: "refunded cannot complete", current: PaymentStatusRefunded, new: PaymentStatusPaid, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isAllowedFinalStatusTransition(test.current, test.new); got != test.want {
				t.Fatalf("isAllowedFinalStatusTransition(%q, %q) = %t, want %t", test.current, test.new, got, test.want)
			}
		})
	}
}
