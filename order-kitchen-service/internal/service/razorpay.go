package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"order-kitchen-service/internal/model"
	"os"
	"regexp"
	"strings"
	"time"
)

var ErrVerificationUnavailable = errors.New("payment verification unavailable")
var ErrPaymentMismatch = errors.New("payment does not match a captured payment for this order")
var razorpayID = regexp.MustCompile(`^pay_[A-Za-z0-9]+$`)

func verifyRazorpayPayment(ctx context.Context, order *model.Order, id string) error {
	if !razorpayID.MatchString(id) {
		return ErrPaymentMismatch
	}
	key, secret := os.Getenv("RAZORPAY_KEY_ID"), os.Getenv("RAZORPAY_KEY_SECRET")
	if key == "" || secret == "" {
		return ErrVerificationUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.razorpay.com/v1/payments/"+id, nil)
	if err != nil {
		return ErrVerificationUnavailable
	}
	req.SetBasicAuth(key, secret)
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ErrVerificationUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 400 || resp.StatusCode == 404 {
		return ErrPaymentMismatch
	}
	if resp.StatusCode != 200 {
		return ErrVerificationUnavailable
	}
	return validateCapture(io.LimitReader(resp.Body, 1<<20), order, id)
}
func validateCapture(body io.Reader, order *model.Order, id string) error {
	var payment struct {
		ID, Status, Currency string
		Amount               int64
		Captured             bool
		AmountRefunded       int64 `json:"amount_refunded"`
		Notes                json.RawMessage
	}
	if json.NewDecoder(body).Decode(&payment) != nil {
		return ErrVerificationUnavailable
	}
	var notes map[string]string
	if payment.ID != id || payment.Status != "captured" || !payment.Captured || payment.AmountRefunded != 0 {
		return ErrPaymentMismatch
	}
	if payment.Currency != "INR" || payment.Amount != int64(math.Round(order.TotalAmount*100)) {
		return ErrPaymentMismatch
	}
	if json.Unmarshal(payment.Notes, &notes) != nil || notes["orderId"] != order.ID || notes["studentId"] != "" {
		return ErrPaymentMismatch
	}
	if order.CustomerEmail == "" || !strings.EqualFold(notes["studentEmail"], order.CustomerEmail) {
		return ErrPaymentMismatch
	}
	return nil
}
