package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"wallet-service/internal/model"
	"wallet-service/internal/repository"

	"github.com/redis/go-redis/v9"
)

var (
	ErrNoPendingOrder         = errors.New("no pending order; place an order before tapping your card")
	ErrPaymentNotInitialized  = errors.New("initialize payment from My Orders before tapping your card")
	ErrInvalidOrderAmount     = errors.New("invalid order amount; no payment was taken")
	ErrOrderServiceDown       = errors.New("order service unavailable; no payment was taken")
	ErrOrderServiceBadStatus  = errors.New("unable to retrieve orders; no payment was taken")
	ErrRegisteredUserNotFound = errors.New("no registered student account found for this email")
	ErrUserServiceDown        = errors.New("user service unavailable; cannot verify registered student")
)

// WalletStore defines persistence operations required by WalletService.
type WalletStore interface {
	GetStudentByRfid(rfid string) (*model.StudentWalletAccount, error)
	GetStudentByEmail(email string) (*model.StudentWalletAccount, error)
	GetStudentById(id string) (*model.StudentWalletAccount, error)
	GetStudentByIdOrEmail(query string) (*model.StudentWalletAccount, error)
	UpdateStudentBalance(studentID string, newBalance float64) error
	CreateStudentWallet(wallet *model.StudentWalletAccount) error
	CreateRechargeRecord(record *model.RechargeRecord) error
	RecentTransactions(ctx context.Context, email string) ([]model.WalletTransaction, error)
	GetRechargeHistory(studentID string) ([]model.RechargeRecord, error)
	GetRechargeSummaryToday() (int, float64, error)
	GetNfcRechargesCount() (int, error)
	GetManualRechargesCount() (int, error)
	ListAllStudents() ([]model.StudentWalletAccount, error)
	FindStudentForRFID(uid, studentID, name string) (*model.StudentWalletAccount, error)
	ChargeOrderOnce(ctx context.Context, studentID, orderID string, amount float64, itemsSummary, deviceID string) (*model.StudentWalletAccount, *model.WalletPayment, bool, error)
	GetRecentPaymentForStudent(studentID string, within time.Duration) (*model.WalletPayment, error)
	MarkPaymentOrderSynced(paymentID string) error
	RecordPaymentSyncFailure(paymentID, syncErr string) error
	ListUnsyncedPayments() ([]model.WalletPayment, error)
	LinkCardToStudent(ctx context.Context, email, name, phone, studentCode string, forceReplace bool) (*model.StudentWalletAccount, error)
	ExecuteRechargeAtomic(ctx context.Context, params repository.RechargeTxParams) (*model.StudentWalletAccount, *model.RechargeRecord, bool, error)
	DeductBalanceAtomic(ctx context.Context, email string, amount float64) error
}

type armedOrderEntry struct {
	OrderID   string    `json:"orderId"`
	Email     string    `json:"email"`
	Items     string    `json:"items,omitempty"`
	Total     float64   `json:"total"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type WalletService struct {
	repo            WalletStore
	rdb             *redis.Client
	httpClient      *http.Client
	orderServiceURL string
	userServiceURL  string
	tapBroker       *RfidTapBroker
	deskModeMu      sync.RWMutex
	deskModeUntil   time.Time
	armedMu         sync.RWMutex
	armedOrders     map[string]armedOrderEntry
}

func NewWalletService(repo WalletStore, opts ...func(*WalletService)) *WalletService {
	orderURL := strings.TrimRight(os.Getenv("ORDER_KITCHEN_SERVICE_URL"), "/")
	if orderURL == "" {
		orderURL = "http://localhost:8084"
	}
	userURL := strings.TrimRight(os.Getenv("USER_SERVICE_URL"), "/")
	if userURL == "" {
		userURL = "http://localhost:8081"
	}
	s := &WalletService{
		repo:            repo,
		httpClient:      &http.Client{Timeout: 3 * time.Second},
		orderServiceURL: orderURL,
		userServiceURL:  userURL,
		tapBroker:       NewRfidTapBroker(),
		armedOrders:     make(map[string]armedOrderEntry),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func WithUserServiceURL(url string) func(*WalletService) {
	return func(s *WalletService) {
		s.userServiceURL = strings.TrimRight(url, "/")
	}
}

func WithRedis(rdb *redis.Client) func(*WalletService) {
	return func(s *WalletService) {
		s.rdb = rdb
	}
}

func WithOrderServiceURL(url string) func(*WalletService) {
	return func(s *WalletService) {
		s.orderServiceURL = strings.TrimRight(url, "/")
	}
}

func WithHTTPClient(client *http.Client) func(*WalletService) {
	return func(s *WalletService) {
		if client != nil {
			s.httpClient = client
		}
	}
}

func (s *WalletService) GetStudentByRfid(rfid string) (*model.StudentWalletAccount, error) {
	return s.repo.GetStudentByRfid(rfid)
}

func (s *WalletService) GetStudentByIdOrEmail(query string) (*model.StudentWalletAccount, error) {
	return s.repo.GetStudentByIdOrEmail(query)
}

func (s *WalletService) GetRechargeHistory(studentID string) ([]model.RechargeRecord, error) {
	return s.repo.GetRechargeHistory(studentID)
}

func (s *WalletService) GetRechargeSummaryToday() (map[string]interface{}, error) {
	count, amount, err := s.repo.GetRechargeSummaryToday()
	if err != nil {
		return nil, err
	}

	nfcCount, err := s.repo.GetNfcRechargesCount()
	if err != nil {
		return nil, err
	}

	manualCount, err := s.repo.GetManualRechargesCount()
	if err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"todaysTotalCount":     count,
		"todaysTotalAmount":    amount,
		"nfcRechargesCount":    nfcCount,
		"manualRechargesCount": manualCount,
	}, nil
}

func (s *WalletService) ProcessNfcRecharge(req model.NfcRechargeRequest) (*model.StudentWalletAccount, *model.RechargeRecord, bool, error) {
	student, record, alreadyProcessed, err := s.repo.ExecuteRechargeAtomic(context.Background(), repository.RechargeTxParams{
		LookupByRFID:   req.RFIDCardID,
		Amount:         req.Amount,
		Method:         "nfc",
		PaymentType:    req.PaymentType,
		RechargedBy:    req.RechargedBy,
		IdempotencyKey: req.IdempotencyKey,
	})
	if err != nil {
		if errors.Is(err, repository.ErrWalletNotFound) {
			return nil, nil, false, fmt.Errorf("NFC Card \"%s\" not recognized in system", req.RFIDCardID)
		}
		return nil, nil, false, err
	}
	return student, record, alreadyProcessed, nil
}

func (s *WalletService) ProcessManualRecharge(req model.ManualRechargeRequest) (*model.StudentWalletAccount, *model.RechargeRecord, bool, error) {
	lookupKey := strings.TrimSpace(req.StudentID)
	if lookupKey == "" {
		lookupKey = strings.TrimSpace(req.Email)
	}
	student, record, alreadyProcessed, err := s.repo.ExecuteRechargeAtomic(context.Background(), repository.RechargeTxParams{
		LookupByIDOrMail: lookupKey,
		CreateIfMissing:  true,
		NewStudentID:     req.StudentID,
		NewName:          req.Name,
		NewEmail:         req.Email,
		Amount:           req.Amount,
		Method:           "manual",
		PaymentType:      req.PaymentType,
		RechargedBy:      req.RechargedBy,
		IdempotencyKey:   req.IdempotencyKey,
	})
	if err != nil {
		return nil, nil, false, err
	}
	return student, record, alreadyProcessed, nil
}

func (s *WalletService) DeductBalance(req model.DeductBalanceRequest) error {
	err := s.repo.DeductBalanceAtomic(context.Background(), req.Email, req.Amount)
	if err != nil {
		var insErr *repository.InsufficientBalanceError
		if errors.As(err, &insErr) {
			return fmt.Errorf("Insufficient RFID wallet balance! Current: ₹%.2f", insErr.Available)
		}
		if errors.Is(err, repository.ErrWalletNotFound) {
			return errors.New("student wallet account not found")
		}
		return err
	}
	return nil
}

func (s *WalletService) ProcessOnlineRecharge(studentID string, amount float64, paymentID string, paymentMethod string) (*model.StudentWalletAccount, *model.RechargeRecord, error) {
	student, record, _, err := s.repo.ExecuteRechargeAtomic(context.Background(), repository.RechargeTxParams{
		LookupByIDOrMail: studentID,
		Amount:           amount,
		Method:           "online",
		PaymentType:      paymentMethod,
		RechargedBy:      "Razorpay Webhook",
		RecordID:         paymentID,
		IdempotencyKey:   paymentID,
	})
	if err != nil {
		if errors.Is(err, repository.ErrWalletNotFound) {
			return nil, nil, fmt.Errorf("student wallet account not found for ID/Email: %s", studentID)
		}
		return nil, nil, fmt.Errorf("failed to save payment recharge record (duplicate or DB error): %v", err)
	}
	return student, record, nil
}

func (s *WalletService) ListAllStudents() ([]model.StudentWalletAccount, error) {
	return s.repo.ListAllStudents()
}

func urlEncode(str string) string {
	return strings.ReplaceAll(str, " ", "+")
}

// RfidPaymentResult summarizes the outcome of a physical RFID card tap payment.
type RfidPaymentResult struct {
	Student      *model.StudentWalletAccount
	Payment      *model.WalletPayment
	AlreadyPaid  bool
	DeskScanOnly bool
}

// SubscribeRfidTaps subscribes to real-time RFID hardware tap events.
func (s *WalletService) SubscribeRfidTaps() (<-chan model.LiveRfidTapEvent, func()) {
	return s.tapBroker.Subscribe()
}

// SetDeskListenMode toggles a short-lived desk recharge scan lock so hardware taps
// at the cashier desk don't auto-pay pending orders while recharging.
func (s *WalletService) SetDeskListenMode(ctx context.Context, enabled bool) error {
	const deskModeTTL = 90 * time.Second

	s.deskModeMu.Lock()
	if enabled {
		s.deskModeUntil = time.Now().Add(deskModeTTL)
	} else {
		s.deskModeUntil = time.Time{}
	}
	s.deskModeMu.Unlock()

	if s.rdb == nil {
		return nil
	}
	key := "rfid:desk_listen_mode"
	if enabled {
		return s.rdb.Set(ctx, key, "1", deskModeTTL).Err()
	}
	return s.rdb.Del(ctx, key).Err()
}

// IsDeskListenMode returns true if the cashier desk recently requested scan-only mode.
func (s *WalletService) IsDeskListenMode(ctx context.Context) bool {
	s.deskModeMu.RLock()
	memActive := !s.deskModeUntil.IsZero() && time.Now().Before(s.deskModeUntil)
	s.deskModeMu.RUnlock()

	if s.rdb == nil {
		return memActive
	}
	exists, err := s.rdb.Exists(ctx, "rfid:desk_listen_mode").Result()
	if err != nil {
		return memActive
	}
	return exists > 0
}

func isExplicitDeskScanMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "desk", "scan", "recharge", "desk_scan":
		return true
	default:
		return false
	}
}

// GetLatestLiveTap returns the most recent hardware RFID tap event cached in Redis.
func (s *WalletService) GetLatestLiveTap(ctx context.Context) (*model.LiveRfidTapEvent, error) {
	if s.rdb == nil {
		return nil, redis.Nil
	}
	val, err := s.rdb.Get(ctx, "rfid:live_tap:latest").Result()
	if err != nil {
		return nil, err
	}
	var evt model.LiveRfidTapEvent
	if err := json.Unmarshal([]byte(val), &evt); err != nil {
		return nil, err
	}
	return &evt, nil
}

func (s *WalletService) emitLiveTap(ctx context.Context, evt model.LiveRfidTapEvent) {
	if evt.EventID == "" {
		evt.EventID = fmt.Sprintf("tap-%d", time.Now().UnixNano())
	}
	if evt.TappedAt.IsZero() {
		evt.TappedAt = time.Now()
	}
	if s.rdb != nil {
		if b, err := json.Marshal(evt); err == nil {
			_ = s.rdb.Set(ctx, "rfid:live_tap:latest", b, 5*time.Minute).Err()
		}
	}
	if s.tapBroker != nil {
		s.tapBroker.Publish(evt)
	}
}

func armedOrderRedisKey(email string) string {
	return "rfid:armed_order:" + strings.ToLower(strings.TrimSpace(email))
}

// ArmOrderForRfid calculates/verifies an unpaid order from order-kitchen-service and arms it
// so the student's next RFID box tap pays specifically this order.
func (s *WalletService) ArmOrderForRfid(ctx context.Context, email, orderID string) (*model.ArmedRfidOrderResult, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	cleanOrderID := strings.TrimSpace(orderID)
	if cleanEmail == "" || cleanOrderID == "" {
		return nil, errors.New("email and orderId are required")
	}

	order, err := s.fetchInternalOrderByID(ctx, cleanOrderID, cleanEmail)
	if err != nil {
		return nil, err
	}
	if order.Total <= 0 {
		return nil, ErrInvalidOrderAmount
	}

	const armTTL = 3 * time.Minute
	entry := armedOrderEntry{
		OrderID:   order.ID,
		Email:     cleanEmail,
		Items:     order.Items,
		Total:     order.Total,
		ExpiresAt: time.Now().Add(armTTL),
	}

	s.armedMu.Lock()
	if s.armedOrders == nil {
		s.armedOrders = make(map[string]armedOrderEntry)
	}
	s.armedOrders[cleanEmail] = entry
	s.armedMu.Unlock()

	if s.rdb != nil {
		if b, mErr := json.Marshal(entry); mErr == nil {
			_ = s.rdb.Set(ctx, armedOrderRedisKey(cleanEmail), b, armTTL).Err()
		}
	}

	var balance float64
	var isLinked bool
	if student, sErr := s.repo.GetStudentByEmail(cleanEmail); sErr == nil && student != nil {
		balance = student.Balance
		isLinked = student.GetRFIDCardID() != "" && !strings.HasPrefix(strings.ToUpper(student.StudentID), "UNLINKED-")
	}

	return &model.ArmedRfidOrderResult{
		Success:           true,
		OrderID:           order.ID,
		Email:             cleanEmail,
		Items:             order.Items,
		Total:             order.Total,
		Balance:           balance,
		IsCardLinked:      isLinked,
		SufficientBalance: isLinked && balance >= order.Total,
		ExpiresInSeconds:  int(armTTL.Seconds()),
		ArmedAt:           time.Now(),
	}, nil
}

// DisarmOrderForRfid clears any waiting RFID payment intent for a student email.
func (s *WalletService) DisarmOrderForRfid(ctx context.Context, email string) error {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return nil
	}
	s.armedMu.Lock()
	delete(s.armedOrders, cleanEmail)
	s.armedMu.Unlock()

	if s.rdb != nil {
		return s.rdb.Del(ctx, armedOrderRedisKey(cleanEmail)).Err()
	}
	return nil
}

func (s *WalletService) getArmedOrder(ctx context.Context, email string) (*armedOrderEntry, bool) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return nil, false
	}

	if s.rdb != nil {
		if val, err := s.rdb.Get(ctx, armedOrderRedisKey(cleanEmail)).Result(); err == nil {
			var entry armedOrderEntry
			if uErr := json.Unmarshal([]byte(val), &entry); uErr == nil && entry.OrderID != "" && time.Now().Before(entry.ExpiresAt) {
				return &entry, true
			}
		}
	}

	s.armedMu.RLock()
	entry, ok := s.armedOrders[cleanEmail]
	s.armedMu.RUnlock()
	if !ok || entry.OrderID == "" || time.Now().After(entry.ExpiresAt) {
		return nil, false
	}
	return &entry, true
}

func (s *WalletService) fetchInternalOrderByID(ctx context.Context, orderID, email string) (*model.PendingOrderDTO, error) {
	endpoint := s.orderServiceURL + "/api/internal/orders/" + url.PathEscape(strings.TrimSpace(orderID)) + "?email=" + url.QueryEscape(strings.ToLower(strings.TrimSpace(email)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, ErrOrderServiceDown
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoPendingOrder
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrOrderServiceBadStatus
	}

	var order model.PendingOrderDTO
	if err := json.NewDecoder(resp.Body).Decode(&order); err != nil {
		return nil, ErrOrderServiceBadStatus
	}
	return &order, nil
}

// ProcessRfidOrderPayment identifies the student wallet, verifies an order was explicitly
// initialized for RFID payment via My Orders (or desk scan lock is active), deducts once inside a DB transaction,
// syncs the order to CONFIRMED/PAID, caches the receipt in Redis, and broadcasts a live tap event.
func (s *WalletService) ProcessRfidOrderPayment(ctx context.Context, req model.RfidScanRequest) (*RfidPaymentResult, error) {
	student, err := s.repo.FindStudentForRFID(req.UID, req.StudentID, req.Name)
	if err != nil {
		s.cacheUnlinkedTap(ctx, req)
		s.emitLiveTap(ctx, model.LiveRfidTapEvent{
			DeviceID:    strings.TrimSpace(req.DeviceID),
			UID:         strings.TrimSpace(req.UID),
			StudentCode: strings.TrimSpace(req.StudentID),
			Name:        strings.TrimSpace(req.Name),
			IsLinked:    false,
			Outcome:     "unlinked",
			Message:     "Unlinked RFID card detected",
		})
		return nil, err
	}

	if isExplicitDeskScanMode(req.Mode) || s.IsDeskListenMode(ctx) {
		s.emitLiveTap(ctx, model.LiveRfidTapEvent{
			DeviceID:    strings.TrimSpace(req.DeviceID),
			UID:         strings.TrimSpace(req.UID),
			StudentCode: student.StudentID,
			Name:        student.Name,
			IsLinked:    true,
			Outcome:     "desk_scan",
			Message:     "Card scanned at manager recharge desk",
			Student:     student,
		})
		return &RfidPaymentResult{
			Student:      student,
			DeskScanOnly: true,
		}, nil
	}

	armedOrder, isArmed := s.getArmedOrder(ctx, student.Email)
	if !isArmed {
		// If a double-tap or terminal retry arrives shortly after an initialized tap already completed,
		// return the recent payment result idempotently instead of failing.
		if recent, recErr := s.repo.GetRecentPaymentForStudent(student.StudentID, 30*time.Second); recErr == nil && recent != nil {
			if !recent.OrderSynced {
				_ = s.syncOrderPaid(ctx, recent)
			}
			s.cacheLastPayment(ctx, student.StudentID, recent)
			s.emitLiveTap(ctx, model.LiveRfidTapEvent{
				DeviceID:      strings.TrimSpace(req.DeviceID),
				UID:           strings.TrimSpace(req.UID),
				StudentCode:   student.StudentID,
				Name:          student.Name,
				IsLinked:      true,
				Outcome:       "paid",
				Message:       "Payment already recorded",
				AmountCharged: recent.Amount,
				OrderID:       recent.OrderID,
				Student:       student,
			})
			return &RfidPaymentResult{
				Student:     student,
				Payment:     recent,
				AlreadyPaid: true,
			}, nil
		}

		s.emitLiveTap(ctx, model.LiveRfidTapEvent{
			DeviceID:    strings.TrimSpace(req.DeviceID),
			UID:         strings.TrimSpace(req.UID),
			StudentCode: student.StudentID,
			Name:        student.Name,
			IsLinked:    true,
			Outcome:     "not_initialized",
			Message:     "Card scanned without initializing order payment in My Orders",
			Student:     student,
		})
		return nil, ErrPaymentNotInitialized
	}

	pendingOrder, err := s.fetchInternalOrderByID(ctx, armedOrder.OrderID, student.Email)
	if err != nil {
		if errors.Is(err, ErrNoPendingOrder) {
			_ = s.DisarmOrderForRfid(ctx, student.Email)
			if recent, recErr := s.repo.GetRecentPaymentForStudent(student.StudentID, 30*time.Second); recErr == nil && recent != nil && recent.OrderID == armedOrder.OrderID {
				if !recent.OrderSynced {
					_ = s.syncOrderPaid(ctx, recent)
				}
				s.cacheLastPayment(ctx, student.StudentID, recent)
				return &RfidPaymentResult{
					Student:     student,
					Payment:     recent,
					AlreadyPaid: true,
				}, nil
			}
		}
		return nil, err
	}

	if pendingOrder.Total <= 0 {
		return nil, ErrInvalidOrderAmount
	}

	foodSummary := strings.TrimSpace(pendingOrder.Items)
	if foodSummary == "" {
		foodSummary = "Canteen Food Combo"
	}

	updatedStudent, payment, alreadyPaid, err := s.repo.ChargeOrderOnce(
		ctx,
		student.StudentID,
		pendingOrder.ID,
		pendingOrder.Total,
		foodSummary,
		req.DeviceID,
	)
	if err != nil {
		s.emitLiveTap(ctx, model.LiveRfidTapEvent{
			DeviceID:    strings.TrimSpace(req.DeviceID),
			UID:         strings.TrimSpace(req.UID),
			StudentCode: student.StudentID,
			Name:        student.Name,
			IsLinked:    true,
			Outcome:     "payment_failed",
			Message:     err.Error(),
			OrderID:     pendingOrder.ID,
			Student:     student,
		})
		return nil, err
	}

	if !payment.OrderSynced {
		if syncErr := s.syncOrderPaid(ctx, payment); syncErr == nil {
			payment.OrderSynced = true
		}
	}

	_ = s.DisarmOrderForRfid(ctx, updatedStudent.Email)
	s.cacheLastPayment(ctx, updatedStudent.StudentID, payment)
	s.emitLiveTap(ctx, model.LiveRfidTapEvent{
		DeviceID:      strings.TrimSpace(req.DeviceID),
		UID:           strings.TrimSpace(req.UID),
		StudentCode:   updatedStudent.StudentID,
		Name:          updatedStudent.Name,
		IsLinked:      true,
		Outcome:       "paid",
		Message:       "Order payment processed",
		AmountCharged: payment.Amount,
		OrderID:       payment.OrderID,
		Student:       updatedStudent,
	})

	return &RfidPaymentResult{
		Student:     updatedStudent,
		Payment:     payment,
		AlreadyPaid: alreadyPaid,
	}, nil
}

func (s *WalletService) fetchPendingOrderByEmail(ctx context.Context, email string) (*model.PendingOrderDTO, error) {
	endpoint := s.orderServiceURL + "/api/internal/orders/pending?email=" + url.QueryEscape(strings.ToLower(strings.TrimSpace(email)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, ErrOrderServiceDown
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoPendingOrder
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrOrderServiceBadStatus
	}

	var order model.PendingOrderDTO
	if err := json.NewDecoder(resp.Body).Decode(&order); err != nil {
		return nil, ErrOrderServiceBadStatus
	}
	return &order, nil
}

func (s *WalletService) syncOrderPaid(ctx context.Context, payment *model.WalletPayment) error {
	payload := map[string]interface{}{
		"paymentRef":    payment.PaymentRef,
		"paymentMethod": "CARD",
		"amount":        payment.Amount,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := s.orderServiceURL + "/api/internal/orders/" + url.PathEscape(payment.OrderID) + "/mark-paid"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBuffer(bodyBytes))
	if err != nil {
		_ = s.repo.RecordPaymentSyncFailure(payment.ID, err.Error())
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Wallet-Settlement-Token", os.Getenv("WALLET_SETTLEMENT_TOKEN"))

	resp, err := s.httpClient.Do(req)
	if err != nil {
		_ = s.repo.RecordPaymentSyncFailure(payment.ID, err.Error())
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errMsg := fmt.Sprintf("order-kitchen-service returned status %d", resp.StatusCode)
		_ = s.repo.RecordPaymentSyncFailure(payment.ID, errMsg)
		return errors.New(errMsg)
	}

	if err := s.repo.MarkPaymentOrderSynced(payment.ID); err != nil {
		return err
	}
	return nil
}

// SyncUnsyncedOrderPayments retries order-kitchen-service mark-paid calls for any WalletPayment
// whose initial status sync failed due to transient network or service downtime.
func (s *WalletService) SyncUnsyncedOrderPayments(ctx context.Context) {
	payments, err := s.repo.ListUnsyncedPayments()
	if err != nil || len(payments) == 0 {
		return
	}
	for i := range payments {
		p := payments[i]
		if err := s.syncOrderPaid(ctx, &p); err != nil {
			log.Printf("[OrderSyncWorker] Retry failed for order %s (payment %s): %v", p.OrderID, p.ID, err)
		} else {
			log.Printf("[OrderSyncWorker] Successfully synced paid status for order %s", p.OrderID)
		}
	}
}

// StartOrderSyncWorker periodically reconciles any unsynced WalletPayments with order-kitchen-service.
func (s *WalletService) StartOrderSyncWorker(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	s.SyncUnsyncedOrderPayments(ctx)
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.SyncUnsyncedOrderPayments(ctx)
			}
		}
	}()
}

func (s *WalletService) cacheLastPayment(ctx context.Context, studentID string, payment *model.WalletPayment) {
	if s.rdb == nil || payment == nil {
		return
	}
	lastPay := map[string]string{
		"orderId":    payment.OrderID,
		"paymentRef": payment.PaymentRef,
		"amount":     fmt.Sprintf("%.2f", payment.Amount),
		"balance":    fmt.Sprintf("%.2f", payment.NewBalance),
		"food":       payment.ItemsSummary,
		"date":       payment.CreatedAt.Format("2006-01-02"),
		"time":       payment.CreatedAt.Format("15:04:05"),
	}
	if payBytes, err := json.Marshal(lastPay); err == nil {
		_ = s.rdb.Set(ctx, "rfid:last_payment:"+studentID, payBytes, 24*time.Hour).Err()
	}
}

type authUserDTO struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
}

func (s *WalletService) lookupRegisteredUserByEmail(ctx context.Context, email string) (*authUserDTO, error) {
	endpoint := s.userServiceURL + "/api/internal/users/lookup?email=" + url.QueryEscape(strings.ToLower(strings.TrimSpace(email)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, ErrUserServiceDown
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrRegisteredUserNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUserServiceDown
	}

	var user authUserDTO
	if err := json.NewDecoder(resp.Body).Decode(&user); err != nil {
		return nil, ErrUserServiceDown
	}
	return &user, nil
}

func (s *WalletService) syncUserCardUID(ctx context.Context, email, cardUID string) {
	body, err := json.Marshal(map[string]string{
		"email":   email,
		"cardUid": cardUID,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.userServiceURL+"/api/internal/users/card-uid", bytes.NewBuffer(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := s.httpClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

// LinkCard verifies the student exists in user-service, binds the physical card's StudentCode
// to their wallet account uniquely, and clears any captured tap cache.
func (s *WalletService) LinkCard(ctx context.Context, req model.LinkCardRequest) (*model.StudentWalletAccount, error) {
	user, err := s.lookupRegisteredUserByEmail(ctx, req.Email)
	if err != nil {
		return nil, err
	}

	account, err := s.repo.LinkCardToStudent(ctx, user.Email, user.Name, user.Phone, req.StudentCode, req.ForceReplace)
	if err != nil {
		return nil, err
	}

	s.syncUserCardUID(ctx, user.Email, account.StudentID)
	if s.rdb != nil {
		_ = s.rdb.Del(ctx, "rfid:link_capture:latest").Err()
	}
	return account, nil
}

// GetWalletProfileByEmail returns read-only masked card link status for the authenticated student.
func (s *WalletService) GetWalletProfileByEmail(ctx context.Context, email string) (*model.WalletProfileResponse, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return nil, errors.New("email is required")
	}

	student, err := s.repo.GetStudentByEmail(cleanEmail)
	if err != nil {
		return &model.WalletProfileResponse{
			Email:    cleanEmail,
			Balance:  0,
			IsLinked: false,
		}, nil
	}

	cardCode := student.GetRFIDCardID()
	isLinked := cardCode != "" && !strings.HasPrefix(strings.ToUpper(student.StudentID), "UNLINKED-")
	masked := ""
	if isLinked {
		masked = maskStudentCode(cardCode)
	}

	return &model.WalletProfileResponse{
		Email:          student.Email,
		Name:           student.Name,
		Balance:        student.Balance,
		IsLinked:       isLinked,
		MaskedCardCode: masked,
	}, nil
}

// ListRegisteredStudentsWithWallet returns all registered CUSTOMER accounts combined with wallet link status.
func (s *WalletService) ListRegisteredStudentsWithWallet(ctx context.Context) ([]model.RegisteredStudentDTO, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.userServiceURL+"/api/internal/users/students", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, ErrUserServiceDown
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUserServiceDown
	}

	var users []authUserDTO
	if err := json.NewDecoder(resp.Body).Decode(&users); err != nil {
		return nil, ErrUserServiceDown
	}

	wallets, err := s.repo.ListAllStudents()
	if err != nil {
		return nil, err
	}
	walletByEmail := make(map[string]model.StudentWalletAccount, len(wallets))
	for _, w := range wallets {
		walletByEmail[strings.ToLower(strings.TrimSpace(w.Email))] = w
	}

	out := make([]model.RegisteredStudentDTO, 0, len(users))
	for _, u := range users {
		emailKey := strings.ToLower(strings.TrimSpace(u.Email))
		item := model.RegisteredStudentDTO{
			UserID: u.ID,
			Name:   u.Name,
			Email:  emailKey,
			Phone:  u.Phone,
		}
		if w, ok := walletByEmail[emailKey]; ok {
			item.Balance = w.Balance
			item.StudentID = w.StudentID
			item.RFIDCardID = w.GetRFIDCardID()
			item.IsLinked = item.RFIDCardID != "" && !strings.HasPrefix(strings.ToUpper(w.StudentID), "UNLINKED-")
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *WalletService) cacheUnlinkedTap(ctx context.Context, req model.RfidScanRequest) {
	if s.rdb == nil {
		return
	}
	code := strings.TrimSpace(req.StudentID)
	uid := strings.TrimSpace(req.UID)
	if code == "" && uid == "" {
		return
	}
	tap := model.CapturedRfidTapDTO{
		UID:         uid,
		StudentCode: code,
		Name:        strings.TrimSpace(req.Name),
		DeviceID:    strings.TrimSpace(req.DeviceID),
		TappedAt:    time.Now(),
	}
	if b, err := json.Marshal(tap); err == nil {
		_ = s.rdb.Set(ctx, "rfid:link_capture:latest", b, 60*time.Second).Err()
	}
}

// GetLatestCapturedTap retrieves the most recent unlinked card tap cached by the ESP32 terminal.
func (s *WalletService) GetLatestCapturedTap(ctx context.Context) (*model.CapturedRfidTapDTO, error) {
	if s.rdb == nil {
		return nil, redis.Nil
	}
	val, err := s.rdb.Get(ctx, "rfid:link_capture:latest").Result()
	if err != nil {
		return nil, err
	}
	var tap model.CapturedRfidTapDTO
	if err := json.Unmarshal([]byte(val), &tap); err != nil {
		return nil, err
	}
	return &tap, nil
}

func maskStudentCode(code string) string {
	trimmed := strings.TrimSpace(code)
	if len(trimmed) <= 4 {
		return "••••"
	}
	return "•••••" + trimmed[len(trimmed)-4:]
}

func (s *WalletService) RecentTransactions(ctx context.Context, email string) ([]model.WalletTransaction, error) {
	return s.repo.RecentTransactions(ctx, strings.ToLower(strings.TrimSpace(email)))
}
