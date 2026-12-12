package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
	"wallet-service/internal/config"
	"wallet-service/internal/model"
	"wallet-service/internal/repository"
	"wallet-service/internal/service"

	"github.com/gin-gonic/gin"
)

type WalletHandler struct {
	srv           *service.WalletService
	webhookSecret string
}

func NewWalletHandler(srv *service.WalletService) *WalletHandler {
	secret := os.Getenv("RAZORPAY_WEBHOOK_SECRET")
	if secret == "" {
		log.Fatal("RAZORPAY_WEBHOOK_SECRET must be set")
	}
	return &WalletHandler{srv: srv, webhookSecret: secret}
}

// GetBalance returns the float64 balance for a given userId (student ID) or email
func (h *WalletHandler) GetBalance(c *gin.Context) {
	userId := c.Query("userId")
	email := c.Query("email")
	rfid := c.Query("rfid")

	var student *model.StudentWalletAccount
	var err error

	if userId != "" {
		student, err = h.srv.GetStudentByIdOrEmail(userId)
	} else if email != "" {
		student, err = h.srv.GetStudentByIdOrEmail(email)
	} else if rfid != "" {
		student, err = h.srv.GetStudentByRfid(rfid)
	} else {
		c.JSON(http.StatusBadRequest, gin.H{"error": "At least one of 'userId', 'email', or 'rfid' is required"})
		return
	}

	if err != nil {
		if email != "" {
			c.JSON(http.StatusOK, gin.H{
				"studentId": "",
				"email":     email,
				"balance":   0.0,
			})
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "Wallet account not found", "details": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"studentId": student.StudentID,
		"email":     student.Email,
		"balance":   student.Balance,
	})
}

// GetStudent queries a student profile by search string (query) or rfid
func (h *WalletHandler) GetStudent(c *gin.Context) {
	rfid := c.Query("rfid")
	query := c.Query("query")

	var student *model.StudentWalletAccount
	var err error

	if rfid != "" {
		student, err = h.srv.GetStudentByRfid(rfid)
	} else if query != "" {
		student, err = h.srv.GetStudentByIdOrEmail(query)
	} else {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Either 'rfid' or 'query' is required"})
		return
	}

	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Student wallet profile not found"})
		return
	}

	c.JSON(http.StatusOK, student)
}

// NfcRecharge handles card swipe top-ups
func (h *WalletHandler) NfcRecharge(c *gin.Context) {
	var req model.NfcRechargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	student, record, alreadyProcessed, err := h.srv.ProcessNfcRecharge(req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}

	msg := "NFC Wallet Recharge successful!"
	if alreadyProcessed {
		msg = "Recharge already processed!"
	}

	c.JSON(http.StatusOK, gin.H{
		"success":          true,
		"alreadyProcessed": alreadyProcessed,
		"message":          msg,
		"record":           record,
		"updatedStudent":   student,
	})
}

// ManualRecharge handles cashier desk manual top-ups
func (h *WalletHandler) ManualRecharge(c *gin.Context) {
	var req model.ManualRechargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	student, record, alreadyProcessed, err := h.srv.ProcessManualRecharge(req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}

	msg := "Manual Wallet Recharge successful!"
	if alreadyProcessed {
		msg = "Recharge already processed!"
	}

	c.JSON(http.StatusOK, gin.H{
		"success":          true,
		"alreadyProcessed": alreadyProcessed,
		"message":          msg,
		"record":           record,
		"updatedStudent":   student,
	})
}

// DeductBalance handles digital wallet deductions during checkout
func (h *WalletHandler) DeductBalance(c *gin.Context) {
	var req model.DeductBalanceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	err := h.srv.DeductBalance(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Payment successful!",
	})
}

// GetHistory returns list of recharge transactions
func (h *WalletHandler) GetHistory(c *gin.Context) {
	studentId := c.Query("studentId")
	history, err := h.srv.GetRechargeHistory(studentId)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch recharge history"})
		return
	}
	c.JSON(http.StatusOK, history)
}

// GetSummary returns dashboard metrics cards summary stats
func (h *WalletHandler) GetSummary(c *gin.Context) {
	summary, err := h.srv.GetRechargeSummaryToday()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load wallet dashboard stats"})
		return
	}
	c.JSON(http.StatusOK, summary)
}

// RazorpayWebhook handles incoming payment capture notifications from Razorpay
func (h *WalletHandler) RazorpayWebhook(c *gin.Context) {
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read request body"})
		return
	}

	// 1. Read signature header
	sigHeader := c.GetHeader("X-Razorpay-Signature")

	// 2. Validate signature using stored webhookSecret
	mac := hmac.New(sha256.New, []byte(h.webhookSecret))
	mac.Write(bodyBytes)
	expectedSig := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expectedSig), []byte(sigHeader)) {
		log.Printf("[Error] Webhook signature verification failed. Expected: %s, Received: %s", expectedSig, sigHeader)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid webhook signature"})
		return
	}

	// 3. Parse JSON payload
	var payload model.RazorpayWebhookPayload
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON payload"})
		return
	}

	// 4. Process only payment.captured event
	if payload.Event == "payment.captured" {
		payment := payload.Payload.Payment.Entity
		studentID := payment.Notes.StudentID
		if studentID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Student ID missing from payment notes"})
			return
		}

		// Amount is in paise, convert to INR
		amountINR := payment.Amount / 100.0

		// Update wallet balance via service layer
		student, record, err := h.srv.ProcessOnlineRecharge(studentID, amountINR, payment.ID, payment.Method)
		if err != nil {
			log.Printf("[Error] Failed to process online recharge: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		log.Printf("[Success] Online recharge processed for Student: %s, Amount: ₹%.2f, PaymentID: %s", studentID, amountINR, payment.ID)
		c.JSON(http.StatusOK, gin.H{
			"success":        true,
			"message":        "Payment captured and wallet credited successfully",
			"paymentId":      payment.ID,
			"studentId":      studentID,
			"amount":         amountINR,
			"record":         record,
			"updatedStudent": student,
		})
		return
	}

	// Handle other events gracefully (ignore them but return 200 OK)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Webhook received but not processed (ignored event: " + payload.Event + ")",
	})
}

// OnlineRecharge handles direct Razorpay/online payment captures from the authenticated client
func (h *WalletHandler) OnlineRecharge(c *gin.Context) {
	var req model.OnlineRechargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	student, record, err := h.srv.ProcessOnlineRecharge(req.Email, req.Amount, req.PaymentID, req.PaymentMethod)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":        true,
		"message":        "Wallet recharged successfully via Razorpay!",
		"record":         record,
		"updatedStudent": student,
	})
}

func (h *WalletHandler) RfidScan(c *gin.Context) {
	var req model.RfidScanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}

	result, err := h.srv.ProcessRfidOrderPayment(c.Request.Context(), req)
	if err != nil {
		var insErr *repository.InsufficientBalanceError
		switch {
		case errors.Is(err, repository.ErrWalletNotFound):
			c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Student wallet account not found"})
		case errors.Is(err, service.ErrPaymentNotInitialized):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": "Initialize payment in My Orders before tapping your card."})
		case errors.Is(err, service.ErrNoPendingOrder):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": "No pending order. Place an order before tapping your card."})
		case errors.Is(err, service.ErrInvalidOrderAmount):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": "Invalid order amount. No payment was taken."})
		case errors.Is(err, service.ErrOrderServiceDown):
			c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "error": "Order service unavailable. No payment was taken."})
		case errors.Is(err, service.ErrOrderServiceBadStatus):
			c.JSON(http.StatusBadGateway, gin.H{"success": false, "error": "Unable to retrieve orders. No payment was taken."})
		case errors.As(err, &insErr):
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"error":   "Insufficient balance! Required: Rs." + formatAmount(insErr.Required) + ", Balance: Rs." + formatAmount(insErr.Available),
			})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Payment processing failed"})
		}
		return
	}

	if result.DeskScanOnly {
		c.JSON(http.StatusOK, gin.H{
			"success":  true,
			"message":  "Card scanned at manager desk",
			"deskScan": true,
			"student":  result.Student.Name,
			"amount":   0,
			"balance":  result.Student.Balance,
			"food":     "Wallet Desk Scan",
		})
		return
	}

	message := "Payment successful!"
	if result.AlreadyPaid {
		message = "Payment already recorded!"
	}

	c.JSON(http.StatusOK, gin.H{
		"success":     true,
		"message":     message,
		"alreadyPaid": result.AlreadyPaid,
		"orderId":     result.Payment.OrderID,
		"paymentRef":  result.Payment.PaymentRef,
		"orderSynced": result.Payment.OrderSynced,
		"student":     result.Student.Name,
		"amount":      result.Payment.Amount,
		"balance":     result.Payment.NewBalance,
		"food":        result.Payment.ItemsSummary,
	})
}

func formatAmount(v float64) string {
	return fmt.Sprintf("%.2f", v)
}

func (h *WalletHandler) GetLastPayment(c *gin.Context) {
	studentID := c.Query("student_id")
	if studentID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "student_id is required"})
		return
	}

	ctx := context.Background()
	val, err := config.RDB.Get(ctx, "rfid:last_payment:"+studentID).Result()
	if err != nil {
		// Fallback to searching by card UID if they queried with UID
		val, err = config.RDB.Get(ctx, "rfid:last_payment:RFID-"+studentID).Result()
		if err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "No payment history found"})
			return
		}
	}

	c.Data(http.StatusOK, "application/json", []byte(val))
}

func (h *WalletHandler) ListStudents(c *gin.Context) {
	students, err := h.srv.ListAllStudents()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch student accounts"})
		return
	}
	c.JSON(http.StatusOK, students)
}

func requireManagerRole(c *gin.Context) bool {
	role := strings.ToUpper(strings.TrimSpace(c.GetHeader("X-User-Role")))
	if role != "MANAGER" && role != "ADMIN" {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only authorized managers or admins can perform card linking"})
		return false
	}
	return true
}

// GetMyWalletProfile returns read-only masked card link status for the authenticated student.
func (h *WalletHandler) GetMyWalletProfile(c *gin.Context) {
	email := strings.TrimSpace(c.GetHeader("X-User-Email"))
	if email == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated user email is required"})
		return
	}

	profile, err := h.srv.GetWalletProfileByEmail(c.Request.Context(), email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch wallet profile"})
		return
	}
	c.JSON(http.StatusOK, profile)
}

// LinkCard binds a physical student code / RFID card to a registered student account (MANAGER/ADMIN only).
func (h *WalletHandler) LinkCard(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}

	var req model.LinkCardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	account, err := h.srv.LinkCard(c.Request.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrRegisteredUserNotFound):
			c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "No registered student account found for this email"})
		case errors.Is(err, repository.ErrCardAlreadyClaimed):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": "This Student Code / RFID card is already linked to another student"})
		case errors.Is(err, repository.ErrStudentAlreadyLinked):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": "This student already has a different card linked. Enable Replace Existing Card to overwrite."})
		case errors.Is(err, service.ErrUserServiceDown):
			c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "error": "User verification service unavailable"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to link card: " + err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Student RFID card linked successfully!",
		"student": account,
	})
}

// ListRegisteredStudents returns registered students merged with wallet card link status (MANAGER/ADMIN only).
func (h *WalletHandler) ListRegisteredStudents(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}

	list, err := h.srv.ListRegisteredStudentsWithWallet(c.Request.Context())
	if err != nil {
		if errors.Is(err, service.ErrUserServiceDown) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "User service unavailable"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load registered students"})
		return
	}
	c.JSON(http.StatusOK, list)
}

// GetLinkCapture returns the most recent unlinked RFID tap captured by the terminal (MANAGER/ADMIN only).
func (h *WalletHandler) GetLinkCapture(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}

	tap, err := h.srv.GetLatestCapturedTap(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "No recent unlinked card tap captured. Tap the student's card on the reader first."})
		return
	}
	c.JSON(http.StatusOK, tap)
}

// GetLatestLiveTap returns the latest hardware RFID tap event for polling fallback (MANAGER/ADMIN only).
func (h *WalletHandler) GetLatestLiveTap(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}

	evt, err := h.srv.GetLatestLiveTap(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "No recent card tap"})
		return
	}
	c.JSON(http.StatusOK, evt)
}

// ArmOrderRfid initializes RFID box payment for a specific student order from My Orders.
func (h *WalletHandler) ArmOrderRfid(c *gin.Context) {
	email := strings.TrimSpace(c.GetHeader("X-User-Email"))
	if email == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "Authenticated student email is required"})
		return
	}

	var req model.ArmOrderRfidRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}

	res, err := h.srv.ArmOrderForRfid(c.Request.Context(), email, req.OrderID)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrNoPendingOrder):
			c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Order not found or already paid"})
		case errors.Is(err, service.ErrInvalidOrderAmount):
			c.JSON(http.StatusConflict, gin.H{"success": false, "error": err.Error()})
		case errors.Is(err, service.ErrOrderServiceDown):
			c.JSON(http.StatusServiceUnavailable, gin.H{"success": false, "error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to initialize card payment"})
		}
		return
	}
	c.JSON(http.StatusOK, res)
}

// DisarmOrderRfid clears any waiting RFID card payment intent when the student cancels/switches methods.
func (h *WalletHandler) DisarmOrderRfid(c *gin.Context) {
	email := strings.TrimSpace(c.GetHeader("X-User-Email"))
	if email == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "Authenticated student email is required"})
		return
	}
	_ = h.srv.DisarmOrderForRfid(c.Request.Context(), email)
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// GetDeskListenMode reports whether the recharge desk scan lock is currently active.
func (h *WalletHandler) GetDeskListenMode(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": h.srv.IsDeskListenMode(c.Request.Context())})
}

// SetDeskListenMode toggles desk recharge scan lock so tapping at the desk doesn't pay pending orders.
func (h *WalletHandler) SetDeskListenMode(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := h.srv.SetDeskListenMode(c.Request.Context(), req.Enabled); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update desk scan mode"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": req.Enabled})
}

// StreamRfidTaps streams live hardware RFID card taps over Server-Sent Events (MANAGER/ADMIN only).
func (h *WalletHandler) StreamRfidTaps(c *gin.Context) {
	if !requireManagerRole(c) {
		return
	}

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")

	ch, unsubscribe := h.srv.SubscribeRfidTaps()
	defer unsubscribe()

	flusher, canFlush := c.Writer.(http.Flusher)
	_, _ = c.Writer.Write([]byte(": connected\n\n"))
	if canFlush {
		flusher.Flush()
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	ctx := c.Request.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(evt)
			if err != nil {
				continue
			}
			_, _ = c.Writer.Write([]byte("event: rfid_tap\ndata: "))
			_, _ = c.Writer.Write(data)
			_, _ = c.Writer.Write([]byte("\n\n"))
			if canFlush {
				flusher.Flush()
			}
		case <-heartbeat.C:
			_, _ = c.Writer.Write([]byte(": keepalive\n\n"))
			if canFlush {
				flusher.Flush()
			}
		}
	}
}

func (h *WalletHandler) GetMyTransactions(c *gin.Context) {
	email := strings.TrimSpace(c.GetHeader("X-User-Email"))
	if email == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated user email is required"})
		return
	}
	rows, err := h.srv.RecentTransactions(c.Request.Context(), email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Unable to fetch wallet transactions"})
		return
	}
	c.JSON(http.StatusOK, rows)
}
