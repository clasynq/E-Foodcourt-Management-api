package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"wallet-service/internal/config"
	"wallet-service/internal/model"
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

	student, record, err := h.srv.ProcessNfcRecharge(req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":        true,
		"message":        "NFC Wallet Recharge successful!",
		"record":         record,
		"updatedStudent": student,
	})
}

// ManualRecharge handles cashier desk manual top-ups
func (h *WalletHandler) ManualRecharge(c *gin.Context) {
	var req model.ManualRechargeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	student, record, err := h.srv.ProcessManualRecharge(req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":        true,
		"message":        "Manual Wallet Recharge successful!",
		"record":         record,
		"updatedStudent": student,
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

type RfidScanRequest struct {
	DeviceID  string `json:"device_id"`
	UID       string `json:"uid"`
	Name      string `json:"name"`
	StudentID string `json:"student_id"`
}

type Order struct {
	ID          string    `json:"id"`
	Customer    string    `json:"customer"`
	Items       string    `json:"items"`
	Total       float64   `json:"total"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"createdAt"`
}

func (h *WalletHandler) RfidScan(c *gin.Context) {
	var req RfidScanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}

	// 1. Look up student in database by student_id or name or rfid_card_id
	var student model.StudentWalletAccount
	err := config.DB.Where("student_id = ? OR rfid_card_id = ? OR LOWER(name) = ?", req.StudentID, req.UID, strings.ToLower(req.Name)).First(&student).Error
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Student wallet account not found"})
		return
	}

	// 2. Fetch student orders from order-kitchen-service
	orderServiceURL := "http://localhost:8084"
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(orderServiceURL + "/api/student/orders?customer=" + url.QueryEscape(student.Name))
	
	var pendingOrder *Order
	if err == nil && resp.StatusCode == http.StatusOK {
		defer resp.Body.Close()
		var orders []Order
		if jsonErr := json.NewDecoder(resp.Body).Decode(&orders); jsonErr == nil {
			// Find the first order with status == "PENDING"
			for _, o := range orders {
				if strings.ToUpper(o.Status) == "PENDING" {
					pendingOrder = &o
					break
				}
			}
		}
	}

	var chargeAmount float64
	var foodName string
	var orderID string

	if pendingOrder != nil {
		// Real Order Payment
		chargeAmount = pendingOrder.Total
		foodName = pendingOrder.Items
		orderID = pendingOrder.ID
		if foodName == "" {
			foodName = "Canteen Food Combo"
		}
	} else {
		// No pending order -> Perform a mock payment of 50.00 for testing/demo
		chargeAmount = 50.00
		foodName = "Chai & Samosa Combo"
	}

	// 3. Check Balance
	if student.Balance < chargeAmount {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   fmt.Sprintf("Insufficient balance! Required: Rs.%.2f, Balance: Rs.%.2f", chargeAmount, student.Balance),
		})
		return
	}

	// 4. Deduct Balance
	newBalance := student.Balance - chargeAmount
	err = config.DB.Model(&student).Update("balance", newBalance).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database update failed"})
		return
	}

	// 5. If it was a real order, update its status to "PREPARING"
	if orderID != "" {
		statusPayload := map[string]string{"status": "PREPARING"}
		payloadBytes, _ := json.Marshal(statusPayload)
		reqUpdate, _ := http.NewRequest(http.MethodPut, orderServiceURL+"/api/manager/orders/"+orderID+"/status", bytes.NewBuffer(payloadBytes))
		reqUpdate.Header.Set("Content-Type", "application/json")
		respUpdate, errUpdate := client.Do(reqUpdate)
		if errUpdate == nil {
			respUpdate.Body.Close()
		}
	}

	// 6. Save last payment details to Redis for the OLED check
	lastPay := map[string]string{
		"amount": fmt.Sprintf("%.2f", chargeAmount),
		"food":   foodName,
		"date":   time.Now().Format("2006-01-02"),
		"time":   time.Now().Format("15:04:05"),
	}
	payBytes, _ := json.Marshal(lastPay)
	ctx := context.Background()
	config.RDB.Set(ctx, "rfid:last_payment:"+student.StudentID, payBytes, 24*time.Hour)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Payment successful!",
		"student": student.Name,
		"amount":  chargeAmount,
		"balance": newBalance,
		"food":    foodName,
	})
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

