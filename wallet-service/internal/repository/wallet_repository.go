package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"wallet-service/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrWalletNotFound       = errors.New("student wallet account not found")
	ErrInsufficientBalance  = errors.New("insufficient RFID wallet balance")
	ErrCardAlreadyClaimed   = errors.New("this student code or RFID card is already linked to another student account")
	ErrStudentAlreadyLinked = errors.New("this student already has a different RFID card linked")
)

type WalletRepository struct {
	db *gorm.DB
}

func NewWalletRepository(db *gorm.DB) *WalletRepository {
	return &WalletRepository{db: db}
}

// FindStudentForRFID matches a wallet account using non-empty RFID UID or StudentID first.
// It only falls back to Name if neither UID nor StudentID was provided by the terminal.
func (r *WalletRepository) FindStudentForRFID(uid, studentID, name string) (*model.StudentWalletAccount, error) {
	cleanUID := strings.TrimSpace(uid)
	cleanStudentID := strings.TrimSpace(studentID)
	cleanName := strings.TrimSpace(name)

	if cleanUID != "" {
		var student model.StudentWalletAccount
		if err := r.db.Where("UPPER(rfid_card_id) = ?", strings.ToUpper(cleanUID)).First(&student).Error; err == nil {
			return &student, nil
		}
	}
	if cleanStudentID != "" {
		var student model.StudentWalletAccount
		if err := r.db.Where("UPPER(student_id) = ?", strings.ToUpper(cleanStudentID)).First(&student).Error; err == nil {
			return &student, nil
		}
	}
	if cleanUID == "" && cleanStudentID == "" && cleanName != "" {
		var student model.StudentWalletAccount
		if err := r.db.Where("LOWER(name) = ?", strings.ToLower(cleanName)).First(&student).Error; err == nil {
			return &student, nil
		}
	}
	return nil, ErrWalletNotFound
}

// ChargeOrderOnce atomically checks for an existing payment for orderID, locks the student's wallet row,
// verifies balance >= amount, deducts the balance, and inserts a WalletPayment record in one transaction.
func (r *WalletRepository) ChargeOrderOnce(ctx context.Context, studentID, orderID string, amount float64, itemsSummary, deviceID string) (*model.StudentWalletAccount, *model.WalletPayment, bool, error) {
	var resultStudent model.StudentWalletAccount
	var resultPayment model.WalletPayment
	var alreadyPaid bool

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Check if this order was already paid (idempotent guard inside transaction)
		var existing model.WalletPayment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_id = ?", orderID).First(&existing).Error; err == nil {
			var student model.StudentWalletAccount
			if sErr := tx.Where("student_id = ?", existing.StudentID).First(&student).Error; sErr != nil {
				return sErr
			}
			resultStudent = student
			resultPayment = existing
			alreadyPaid = true
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		// 2. Lock the student wallet row to prevent concurrent balance races
		var student model.StudentWalletAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("student_id = ?", studentID).First(&student).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWalletNotFound
			}
			return err
		}

		// 3. Verify sufficient balance
		if student.Balance < amount {
			return &InsufficientBalanceError{Required: amount, Available: student.Balance}
		}

		prevBalance := student.Balance
		newBalance := math.Round((prevBalance-amount)*100) / 100
		now := time.Now()

		// 4. Deduct wallet balance
		if err := tx.Model(&model.StudentWalletAccount{}).
			Where("student_id = ?", student.StudentID).
			Updates(map[string]interface{}{
				"balance":    newBalance,
				"updated_at": now,
			}).Error; err != nil {
			return err
		}
		student.Balance = newBalance
		student.UpdatedAt = now

		// 5. Persist unique payment record
		payment := model.WalletPayment{
			ID:              "PAY-" + orderID,
			OrderID:         orderID,
			PaymentRef:      "RFIDPAY-" + orderID,
			StudentID:       student.StudentID,
			StudentEmail:    student.Email,
			RFIDCardID:      student.GetRFIDCardID(),
			DeviceID:        strings.TrimSpace(deviceID),
			Amount:          amount,
			PreviousBalance: prevBalance,
			NewBalance:      newBalance,
			ItemsSummary:    itemsSummary,
			OrderSynced:     false,
			SyncAttempts:    0,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := tx.Create(&payment).Error; err != nil {
			return err
		}

		resultStudent = student
		resultPayment = payment
		return nil
	})

	if err != nil {
		// Handle concurrent insert race on wallet_payments(order_id) in READ COMMITTED isolation
		if existing, lookupErr := r.GetPaymentByOrderID(orderID); lookupErr == nil && existing != nil {
			var student model.StudentWalletAccount
			if sErr := r.db.WithContext(ctx).Where("student_id = ?", existing.StudentID).First(&student).Error; sErr == nil {
				return &student, existing, true, nil
			}
		}
		return nil, nil, false, err
	}
	return &resultStudent, &resultPayment, alreadyPaid, nil
}

// GetPaymentByOrderID retrieves an existing WalletPayment for a given order ID.
func (r *WalletRepository) GetPaymentByOrderID(orderID string) (*model.WalletPayment, error) {
	var payment model.WalletPayment
	if err := r.db.Where("order_id = ?", orderID).First(&payment).Error; err != nil {
		return nil, err
	}
	return &payment, nil
}

// InsufficientBalanceError carries required and available amounts for clear user feedback.
type InsufficientBalanceError struct {
	Required  float64
	Available float64
}

func (e *InsufficientBalanceError) Error() string {
	return ErrInsufficientBalance.Error()
}

func (e *InsufficientBalanceError) Unwrap() error {
	return ErrInsufficientBalance
}

// GetRecentPaymentForStudent fetches the latest payment for a student within a recent dedup window.
func (r *WalletRepository) GetRecentPaymentForStudent(studentID string, within time.Duration) (*model.WalletPayment, error) {
	var payment model.WalletPayment
	cutoff := time.Now().Add(-within)
	err := r.db.Where("student_id = ? AND created_at >= ?", studentID, cutoff).
		Order("created_at desc").
		First(&payment).Error
	if err != nil {
		return nil, err
	}
	return &payment, nil
}

// MarkPaymentOrderSynced marks a WalletPayment as synchronized with order-kitchen-service.
func (r *WalletRepository) MarkPaymentOrderSynced(paymentID string) error {
	return r.db.Model(&model.WalletPayment{}).
		Where("id = ?", paymentID).
		Updates(map[string]interface{}{
			"order_synced":    true,
			"last_sync_error": "",
			"updated_at":      time.Now(),
		}).Error
}

// RecordPaymentSyncFailure increments sync attempts and records the error for background retry.
func (r *WalletRepository) RecordPaymentSyncFailure(paymentID, syncErr string) error {
	return r.db.Model(&model.WalletPayment{}).
		Where("id = ?", paymentID).
		Updates(map[string]interface{}{
			"sync_attempts":   gorm.Expr("sync_attempts + 1"),
			"last_sync_error": syncErr,
			"updated_at":      time.Now(),
		}).Error
}

// ListUnsyncedPayments returns payments that still need order-kitchen-service status sync.
func (r *WalletRepository) ListUnsyncedPayments() ([]model.WalletPayment, error) {
	var payments []model.WalletPayment
	err := r.db.Where("order_synced = ?", false).Order("created_at asc").Find(&payments).Error
	return payments, err
}

func (r *WalletRepository) GetStudentByRfid(rfid string) (*model.StudentWalletAccount, error) {
	var student model.StudentWalletAccount
	err := r.db.Where("UPPER(rfid_card_id) = ?", strings.ToUpper(rfid)).First(&student).Error
	if err != nil {
		return nil, err
	}
	return &student, nil
}

func (r *WalletRepository) GetStudentByEmail(email string) (*model.StudentWalletAccount, error) {
	var student model.StudentWalletAccount
	err := r.db.Where("LOWER(email) = ?", strings.ToLower(email)).First(&student).Error
	if err != nil {
		return nil, err
	}
	return &student, nil
}

func (r *WalletRepository) GetStudentById(id string) (*model.StudentWalletAccount, error) {
	var student model.StudentWalletAccount
	err := r.db.Where("UPPER(student_id) = ?", strings.ToUpper(id)).First(&student).Error
	if err != nil {
		return nil, err
	}
	return &student, nil
}

func (r *WalletRepository) GetStudentByIdOrEmail(query string) (*model.StudentWalletAccount, error) {
	var student model.StudentWalletAccount
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, gorm.ErrRecordNotFound
	}
	err := r.db.Where("LOWER(student_id) = ? OR LOWER(email) = ?", q, q).First(&student).Error
	if err != nil {
		return nil, err
	}
	return &student, nil
}

// LinkCardToStudent atomically binds a manager-verified studentCode/RFID card to a student email.
func (r *WalletRepository) LinkCardToStudent(ctx context.Context, email, name, phone, studentCode string, forceReplace bool) (*model.StudentWalletAccount, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	code := strings.ToUpper(strings.TrimSpace(studentCode))
	if cleanEmail == "" || code == "" {
		return nil, errors.New("email and studentCode are required")
	}

	var result model.StudentWalletAccount
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Ensure this studentCode / RFID card is not claimed by a different student
		var claimed model.StudentWalletAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("(UPPER(student_id) = ? OR UPPER(rfid_card_id) = ?) AND LOWER(email) <> ?", code, code, cleanEmail).
			First(&claimed).Error; err == nil {
			return ErrCardAlreadyClaimed
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		now := time.Now()
		var existing model.StudentWalletAccount
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("LOWER(email) = ?", cleanEmail).
			First(&existing).Error

		if errors.Is(err, gorm.ErrRecordNotFound) {
			displayName := strings.TrimSpace(name)
			if displayName == "" {
				displayName = strings.Split(cleanEmail, "@")[0]
			}
			account := model.StudentWalletAccount{
				StudentID:  code,
				Name:       displayName,
				Email:      cleanEmail,
				RFIDCardID: &code,
				Department: "General Campus",
				Avatar:     "https://api.dicebear.com/9.x/avataaars/svg?seed=" + strings.ReplaceAll(displayName, " ", "+"),
				Balance:    0.00,
				Phone:      strings.TrimSpace(phone),
				UpdatedAt:  now,
			}
			if createErr := tx.Create(&account).Error; createErr != nil {
				return createErr
			}
			result = account
			return nil
		} else if err != nil {
			return err
		}

		currentCard := existing.GetRFIDCardID()
		if currentCard != "" && !strings.EqualFold(currentCard, code) && !forceReplace {
			return ErrStudentAlreadyLinked
		}

		oldStudentID := existing.StudentID
		updates := map[string]interface{}{
			"student_id":   code,
			"rfid_card_id": code,
			"updated_at":   now,
		}
		if strings.TrimSpace(name) != "" {
			updates["name"] = strings.TrimSpace(name)
			existing.Name = strings.TrimSpace(name)
		}
		if strings.TrimSpace(phone) != "" {
			updates["phone"] = strings.TrimSpace(phone)
			existing.Phone = strings.TrimSpace(phone)
		}

		if err := tx.Model(&model.StudentWalletAccount{}).
			Where("LOWER(email) = ?", cleanEmail).
			Updates(updates).Error; err != nil {
			return err
		}

		// Keep recharge & payment history attached if student_id changed from UNLINKED-* to real code
		if oldStudentID != "" && oldStudentID != code {
			if err := tx.Model(&model.RechargeRecord{}).
				Where("student_id = ?", oldStudentID).
				Updates(map[string]interface{}{"student_id": code, "rfid_card_id": code}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.WalletPayment{}).
				Where("student_id = ?", oldStudentID).
				Updates(map[string]interface{}{"student_id": code, "rfid_card_id": code}).Error; err != nil {
				return err
			}
		}

		existing.StudentID = code
		existing.RFIDCardID = &code
		existing.UpdatedAt = now
		result = existing
		return nil
	})

	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (r *WalletRepository) UpdateStudentBalance(studentID string, newBalance float64) error {
	return r.db.Model(&model.StudentWalletAccount{}).
		Where("student_id = ?", studentID).
		Updates(map[string]interface{}{
			"balance":    newBalance,
			"updated_at": time.Now(),
		}).Error
}

func (r *WalletRepository) CreateStudentWallet(wallet *model.StudentWalletAccount) error {
	wallet.UpdatedAt = time.Now()
	return r.db.Create(wallet).Error
}

func (r *WalletRepository) CreateRechargeRecord(record *model.RechargeRecord) error {
	return r.db.Create(record).Error
}

func (r *WalletRepository) GetRechargeHistory(studentID string) ([]model.RechargeRecord, error) {
	var history []model.RechargeRecord
	var err error
	if studentID != "" {
		err = r.db.Where("student_id = ?", studentID).Order("timestamp desc").Find(&history).Error
	} else {
		err = r.db.Order("timestamp desc").Find(&history).Error
	}
	return history, err
}

func (r *WalletRepository) GetRechargeSummaryToday() (int, float64, error) {
	now := time.Now()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	var stats struct {
		Count  int64
		Amount float64
	}

	err := r.db.Model(&model.RechargeRecord{}).
		Select("count(id) as count, coalesce(sum(amount), 0.0) as amount").
		Where("timestamp >= ? AND status = ?", startOfToday, "success").
		Scan(&stats).Error

	return int(stats.Count), stats.Amount, err
}

func (r *WalletRepository) GetNfcRechargesCount() (int, error) {
	var count int64
	err := r.db.Model(&model.RechargeRecord{}).Where("method = ? AND status = ?", "nfc", "success").Count(&count).Error
	return int(count), err
}

func (r *WalletRepository) GetManualRechargesCount() (int, error) {
	var count int64
	err := r.db.Model(&model.RechargeRecord{}).Where("method = ? AND status = ?", "manual", "success").Count(&count).Error
	return int(count), err
}

func (r *WalletRepository) ListAllStudents() ([]model.StudentWalletAccount, error) {
	var students []model.StudentWalletAccount
	err := r.db.Order("name asc").Find(&students).Error
	return students, err
}

// RechargeTxParams describes an atomic wallet credit + audit log insertion.
type RechargeTxParams struct {
	LookupByRFID     string
	LookupByIDOrMail string
	CreateIfMissing  bool
	NewStudentID     string
	NewName          string
	NewEmail         string
	Amount           float64
	Method           string
	PaymentType      string
	RechargedBy      string
	RecordID         string
	IdempotencyKey   string
}

func generateRechargeID() string {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("RCH-%d", time.Now().UnixNano())
	}
	return "RCH-" + strings.ToUpper(hex.EncodeToString(b))
}

// ExecuteRechargeAtomic credits a student wallet and logs the RechargeRecord inside a single
// PostgreSQL transaction using SELECT ... FOR UPDATE and idempotency-key deduplication.
func (r *WalletRepository) ExecuteRechargeAtomic(ctx context.Context, params RechargeTxParams) (*model.StudentWalletAccount, *model.RechargeRecord, bool, error) {
	cleanKey := strings.TrimSpace(params.IdempotencyKey)
	var outStudent model.StudentWalletAccount
	var outRecord model.RechargeRecord
	var alreadyProcessed bool

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Check idempotency key first so duplicate clicks/retries never double-credit
		if cleanKey != "" {
			var existing model.RechargeRecord
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("idempotency_key = ?", cleanKey).
				First(&existing).Error; err == nil {
				var stu model.StudentWalletAccount
				if sErr := tx.Where("student_id = ?", existing.StudentID).First(&stu).Error; sErr != nil {
					return sErr
				}
				outStudent = stu
				outRecord = existing
				alreadyProcessed = true
				return nil
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}

		// 2. Locate and lock the student wallet row (FOR UPDATE)
		var student model.StudentWalletAccount
		var findErr error
		if params.LookupByRFID != "" {
			findErr = tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("UPPER(rfid_card_id) = ?", strings.ToUpper(strings.TrimSpace(params.LookupByRFID))).
				First(&student).Error
		} else {
			q := strings.ToLower(strings.TrimSpace(params.LookupByIDOrMail))
			findErr = tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("LOWER(student_id) = ? OR LOWER(email) = ?", q, q).
				First(&student).Error
		}

		now := time.Now()
		var prevBalance float64
		var newBalance float64

		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			if !params.CreateIfMissing {
				return ErrWalletNotFound
			}
			prevBalance = 0.0
			newBalance = math.Round(params.Amount*100) / 100
			student = model.StudentWalletAccount{
				StudentID:  strings.ToUpper(strings.TrimSpace(params.NewStudentID)),
				Name:       strings.TrimSpace(params.NewName),
				Email:      strings.ToLower(strings.TrimSpace(params.NewEmail)),
				RFIDCardID: nil,
				Department: "General Campus",
				Avatar:     "https://api.dicebear.com/9.x/avataaars/svg?seed=" + strings.ReplaceAll(strings.TrimSpace(params.NewName), " ", "+"),
				Balance:    newBalance,
				Phone:      "+91 98000 00000",
				UpdatedAt:  now,
			}
			if createErr := tx.Create(&student).Error; createErr != nil {
				return createErr
			}
		} else if findErr != nil {
			return findErr
		} else {
			prevBalance = student.Balance
			newBalance = math.Round((prevBalance+params.Amount)*100) / 100
			if err := tx.Model(&model.StudentWalletAccount{}).
				Where("student_id = ?", student.StudentID).
				Updates(map[string]interface{}{
					"balance":    newBalance,
					"updated_at": now,
				}).Error; err != nil {
				return err
			}
			student.Balance = newBalance
			student.UpdatedAt = now
		}

		recordID := strings.TrimSpace(params.RecordID)
		if recordID == "" {
			recordID = generateRechargeID()
		}
		rechargedBy := strings.TrimSpace(params.RechargedBy)
		if rechargedBy == "" {
			rechargedBy = "Manager"
		}

		record := model.RechargeRecord{
			ID:              recordID,
			IdempotencyKey:  cleanKey,
			StudentID:       student.StudentID,
			StudentName:     student.Name,
			StudentEmail:    student.Email,
			RFIDCardID:      student.GetRFIDCardID(),
			Amount:          params.Amount,
			Method:          params.Method,
			PaymentType:     params.PaymentType,
			PreviousBalance: prevBalance,
			NewBalance:      newBalance,
			Timestamp:       now,
			RechargedBy:     rechargedBy,
			Status:          "success",
		}
		if err := tx.Create(&record).Error; err != nil {
			return err
		}

		outStudent = student
		outRecord = record
		return nil
	})

	if err != nil {
		// Handle concurrent duplicate idempotencyKey / RecordID race in READ COMMITTED isolation
		if cleanKey != "" {
			var existing model.RechargeRecord
			if lErr := r.db.WithContext(ctx).Where("idempotency_key = ?", cleanKey).First(&existing).Error; lErr == nil {
				var stu model.StudentWalletAccount
				if sErr := r.db.WithContext(ctx).Where("student_id = ?", existing.StudentID).First(&stu).Error; sErr == nil {
					return &stu, &existing, true, nil
				}
			}
		}
		return nil, nil, false, err
	}

	return &outStudent, &outRecord, alreadyProcessed, nil
}

// DeductBalanceAtomic locks the student wallet row, checks sufficient funds, and deducts atomically.
func (r *WalletRepository) DeductBalanceAtomic(ctx context.Context, email string, amount float64) error {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var student model.StudentWalletAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("LOWER(email) = ?", cleanEmail).
			First(&student).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrWalletNotFound
			}
			return err
		}
		if student.Balance < amount {
			return &InsufficientBalanceError{Required: amount, Available: student.Balance}
		}
		newBalance := math.Round((student.Balance-amount)*100) / 100
		return tx.Model(&model.StudentWalletAccount{}).
			Where("student_id = ?", student.StudentID).
			Updates(map[string]interface{}{
				"balance":    newBalance,
				"updated_at": time.Now(),
			}).Error
	})
}

func (r *WalletRepository) RecentTransactions(ctx context.Context, email string) ([]model.WalletTransaction, error) {
	rows := make([]model.WalletTransaction, 0)
	err := r.db.WithContext(ctx).Raw(`
 SELECT id, method, amount, new_balance, '' AS order_id, timestamp
 FROM recharge_records WHERE lower(student_email) = ?
 UNION ALL
 SELECT id, 'rfid', -amount, new_balance, order_id, created_at
 FROM wallet_payments WHERE lower(student_email) = ?
 ORDER BY timestamp DESC, id DESC LIMIT 50`, email, email).Scan(&rows).Error
	return rows, err
}
