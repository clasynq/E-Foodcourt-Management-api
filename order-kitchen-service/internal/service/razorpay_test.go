package service

import (
	"order-kitchen-service/internal/model"
	"strings"
	"testing"
)

func TestCaptureMatchesCheckout(t *testing.T) {
	const captured = `{"id":"pay_123","status":"captured","captured":true,"amount":8400,"currency":"INR","amount_refunded":0,"notes":{"studentEmail":"s@example.com","orderId":"order1"}}`
	order := &model.Order{ID: "order1", TotalAmount: 84, CustomerEmail: "s@example.com"}
	if err := validateCapture(strings.NewReader(captured), order, "pay_123"); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"8400", "1"}, {"pay_123", "pay_other"}, {"order1", "other"}, {"true", "false"}, {"INR", "USD"}, {`"status":"captured"`, `"status":"authorized"`}, {"s@example.com", "other@example.com"}, {`"amount_refunded":0`, `"amount_refunded":8400`}, {`"notes":{`, `"notes":{"studentId":"wallet",`}} {
		if err := validateCapture(strings.NewReader(strings.Replace(captured, pair[0], pair[1], 1)), order, "pay_123"); err != ErrPaymentMismatch {
			t.Errorf("accepted mismatch %q: %v", pair, err)
		}
	}
}
