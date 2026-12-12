package model

import "time"

// StudentWalletAccount represents a GORM database schema for student RFID/digital wallet accounts.
type StudentWalletAccount struct {
	StudentID  string    `gorm:"primaryKey;type:varchar(50)" json:"studentId"`
	Name       string    `gorm:"type:varchar(100);not null" json:"name"`
	Email      string    `gorm:"type:varchar(100);uniqueIndex;not null" json:"email"`
	RFIDCardID *string   `gorm:"column:rfid_card_id;type:varchar(50);uniqueIndex" json:"rfidCardId"`
	Department string    `gorm:"type:varchar(100)" json:"department"`
	Avatar     string    `gorm:"type:text" json:"avatar"`
	Balance    float64   `gorm:"type:decimal(10,2);not null;default:0.0" json:"balance"`
	Phone      string    `gorm:"type:varchar(20)" json:"phone"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// GetRFIDCardID safely returns the linked RFID card ID or empty string if unlinked.
func (s *StudentWalletAccount) GetRFIDCardID() string {
	if s == nil || s.RFIDCardID == nil {
		return ""
	}
	return *s.RFIDCardID
}

// RechargeRecord represents a GORM database schema for financial recharge logs.
type RechargeRecord struct {
	ID              string    `gorm:"primaryKey;type:varchar(50)" json:"id"`
	IdempotencyKey  string    `gorm:"column:idempotency_key;type:varchar(100);uniqueIndex:idx_recharge_idempotency,where:idempotency_key <> ''" json:"idempotencyKey,omitempty"`
	StudentID       string    `gorm:"type:varchar(50);not null" json:"studentId"`
	StudentName     string    `gorm:"type:varchar(100)" json:"studentName"`
	StudentEmail    string    `gorm:"type:varchar(100)" json:"studentEmail"`
	RFIDCardID      string    `gorm:"column:rfid_card_id;type:varchar(50)" json:"rfidCardId"`
	Amount          float64   `gorm:"type:decimal(10,2);not null" json:"amount"`
	Method          string    `gorm:"type:varchar(20);not null" json:"method"`      // "nfc" or "manual"
	PaymentType     string    `gorm:"type:varchar(20);not null" json:"paymentType"` // "cash", "upi", "card"
	PreviousBalance float64   `gorm:"type:decimal(10,2);not null" json:"previousBalance"`
	NewBalance      float64   `gorm:"type:decimal(10,2);not null" json:"newBalance"`
	Timestamp       time.Time `json:"timestamp"`
	RechargedBy     string    `gorm:"type:varchar(100)" json:"rechargedBy"`
	Status          string    `gorm:"type:varchar(20);not null" json:"status"` // "success" or "failed"
}

// NfcRechargeRequest is the request payload for NFC tap-and-pay recharge
type NfcRechargeRequest struct {
	RFIDCardID     string  `json:"rfidCardId" binding:"required"`
	Amount         float64 `json:"amount" binding:"required,gt=0"`
	PaymentType    string  `json:"paymentType" binding:"required"` // "cash", "upi", "card"
	RechargedBy    string  `json:"rechargedBy"`
	IdempotencyKey string  `json:"idempotencyKey"`
}

// ManualRechargeRequest is the request payload for cashier-initiated manual recharge
type ManualRechargeRequest struct {
	StudentID      string  `json:"studentId" binding:"required"`
	Name           string  `json:"name" binding:"required"`
	Email          string  `json:"email" binding:"required,email"`
	Amount         float64 `json:"amount" binding:"required,gt=0"`
	PaymentType    string  `json:"paymentType" binding:"required"` // "cash", "upi", "card"
	RechargedBy    string  `json:"rechargedBy"`
	IdempotencyKey string  `json:"idempotencyKey"`
}

// OnlineRechargeRequest is the request payload for online Razorpay checkout recharges
type OnlineRechargeRequest struct {
	Email         string  `json:"email" binding:"required,email"`
	Amount        float64 `json:"amount" binding:"required,gt=0"`
	PaymentID     string  `json:"paymentId" binding:"required"`
	PaymentMethod string  `json:"paymentMethod" binding:"required"`
}

// DeductBalanceRequest is the request payload for digital wallet deductions (e.g. order checkout)
type DeductBalanceRequest struct {
	Email  string  `json:"email" binding:"required,email"`
	Amount float64 `json:"amount" binding:"required,gt=0"`
}

// RazorpayWebhookPayload represents the structure of Razorpay webhook request body.
type RazorpayWebhookPayload struct {
	Entity    string               `json:"entity"`
	AccountID string               `json:"account_id"`
	Event     string               `json:"event"`
	Payload   RazorpayPayloadInner `json:"payload"`
}

type RazorpayPayloadInner struct {
	Payment RazorpayPaymentContainer `json:"payment"`
}

type RazorpayPaymentContainer struct {
	Entity RazorpayPaymentEntity `json:"entity"`
}

type RazorpayPaymentEntity struct {
	ID        string        `json:"id"`
	Amount    float64       `json:"amount"` // in paise (e.g., 50000 for INR 500.00)
	Currency  string        `json:"currency"`
	Status    string        `json:"status"`
	Method    string        `json:"method"`
	Email     string        `json:"email"`
	Contact   string        `json:"contact"`
	Notes     RazorpayNotes `json:"notes"`
	CreatedAt int64         `json:"created_at"`
}

type RazorpayNotes struct {
	StudentID string `json:"studentId"`
}

// WalletPayment records a single idempotent RFID order payment in foodcourt_wallet.
type WalletPayment struct {
	ID              string    `gorm:"primaryKey;type:varchar(64)" json:"id"`
	OrderID         string    `gorm:"type:varchar(50);uniqueIndex;not null" json:"orderId"`
	PaymentRef      string    `gorm:"type:varchar(100);uniqueIndex;not null" json:"paymentRef"`
	StudentID       string    `gorm:"type:varchar(50);index;not null" json:"studentId"`
	StudentEmail    string    `gorm:"type:varchar(100);not null" json:"studentEmail"`
	RFIDCardID      string    `gorm:"column:rfid_card_id;type:varchar(50)" json:"rfidCardId"`
	DeviceID        string    `gorm:"type:varchar(50)" json:"deviceId"`
	Amount          float64   `gorm:"type:decimal(10,2);not null" json:"amount"`
	PreviousBalance float64   `gorm:"type:decimal(10,2);not null" json:"previousBalance"`
	NewBalance      float64   `gorm:"type:decimal(10,2);not null" json:"newBalance"`
	ItemsSummary    string    `gorm:"type:text" json:"itemsSummary"`
	OrderSynced     bool      `gorm:"not null;default:false;index" json:"orderSynced"`
	SyncAttempts    int       `gorm:"not null;default:0" json:"syncAttempts"`
	LastSyncError   string    `gorm:"type:text" json:"lastSyncError,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// RfidScanRequest represents a physical RFID terminal card tap payload.
type RfidScanRequest struct {
	DeviceID  string `json:"device_id"`
	UID       string `json:"uid"`
	Name      string `json:"name"`
	StudentID string `json:"student_id"`
	Mode      string `json:"mode,omitempty"`
}

// PendingOrderDTO represents an unpaid order fetched from order-kitchen-service.
type PendingOrderDTO struct {
	ID            string    `json:"id"`
	UserID        string    `json:"userId"`
	CustomerEmail string    `json:"customerEmail"`
	Customer      string    `json:"customer"`
	Items         string    `json:"items"`
	Total         float64   `json:"total"`
	Status        string    `json:"status"`
	PaymentStatus string    `json:"paymentStatus"`
	CreatedAt     time.Time `json:"createdAt"`
}

// LinkCardRequest represents a manager-verified request to bind a student code/RFID card to a student email.
type LinkCardRequest struct {
	Email        string `json:"email" binding:"required,email"`
	StudentCode  string `json:"studentCode" binding:"required,min=3,max=50"`
	ForceReplace bool   `json:"forceReplace"`
}

// RegisteredStudentDTO merges registered student auth info with wallet card link status for manager view.
type RegisteredStudentDTO struct {
	UserID     string  `json:"userId"`
	Name       string  `json:"name"`
	Email      string  `json:"email"`
	Phone      string  `json:"phone"`
	StudentID  string  `json:"studentId,omitempty"`
	RFIDCardID string  `json:"rfidCardId,omitempty"`
	Balance    float64 `json:"balance"`
	IsLinked   bool    `json:"isLinked"`
}

// WalletProfileResponse returns masked, read-only card link status for the authenticated student.
type WalletProfileResponse struct {
	Email          string  `json:"email"`
	Name           string  `json:"name,omitempty"`
	Balance        float64 `json:"balance"`
	IsLinked       bool    `json:"isLinked"`
	MaskedCardCode string  `json:"maskedCardCode,omitempty"`
}

// CapturedRfidTapDTO stores an unlinked card tap captured on the hardware reader for manager linking.
type CapturedRfidTapDTO struct {
	UID         string    `json:"uid,omitempty"`
	StudentCode string    `json:"studentCode,omitempty"`
	Name        string    `json:"name,omitempty"`
	DeviceID    string    `json:"deviceId,omitempty"`
	TappedAt    time.Time `json:"tappedAt"`
}

// LiveRfidTapEvent represents a real-time RFID card tap broadcast to the manager portal.
type LiveRfidTapEvent struct {
	EventID       string                `json:"eventId"`
	DeviceID      string                `json:"deviceId,omitempty"`
	UID           string                `json:"uid,omitempty"`
	StudentCode   string                `json:"studentCode,omitempty"`
	Name          string                `json:"name,omitempty"`
	IsLinked      bool                  `json:"isLinked"`
	Outcome       string                `json:"outcome"`
	Message       string                `json:"message,omitempty"`
	AmountCharged float64               `json:"amountCharged,omitempty"`
	OrderID       string                `json:"orderId,omitempty"`
	Student       *StudentWalletAccount `json:"student,omitempty"`
	TappedAt      time.Time             `json:"tappedAt"`
}

// ArmOrderRfidRequest represents a student initializing RFID card payment for a specific order.
type ArmOrderRfidRequest struct {
	OrderID string `json:"orderId" binding:"required"`
}

// ArmedRfidOrderResult describes an order armed and waiting for an RFID card tap.
type ArmedRfidOrderResult struct {
	Success           bool      `json:"success"`
	OrderID           string    `json:"orderId"`
	Email             string    `json:"email"`
	Items             string    `json:"items,omitempty"`
	Total             float64   `json:"total"`
	Balance           float64   `json:"balance"`
	IsCardLinked      bool      `json:"isCardLinked"`
	SufficientBalance bool      `json:"sufficientBalance"`
	ExpiresInSeconds  int       `json:"expiresInSeconds"`
	ArmedAt           time.Time `json:"armedAt"`
}

type WalletTransaction struct {
	ID         string    `json:"id"`
	Method     string    `json:"method"`
	Amount     float64   `json:"amount"`
	NewBalance float64   `json:"newBalance"`
	OrderID    string    `json:"orderId,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
}
