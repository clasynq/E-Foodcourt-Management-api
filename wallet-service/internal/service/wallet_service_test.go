package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wallet-service/internal/model"
	"wallet-service/internal/repository"

	"gorm.io/gorm"
)

type fakeWalletStore struct {
	students  map[string]model.StudentWalletAccount
	payments  map[string]model.WalletPayment  // keyed by OrderID
	recharges map[string]model.RechargeRecord // keyed by IdempotencyKey
	charges   int32
}

func strPtr(s string) *string { return &s }

func newFakeWalletStore() *fakeWalletStore {
	return &fakeWalletStore{
		students: map[string]model.StudentWalletAccount{
			"BWU/BTA/23/055": {
				StudentID:  "BWU/BTA/23/055",
				Name:       "Surajit Sutradhar",
				Email:      "surajitsutradhar010@gmail.com",
				RFIDCardID: strPtr("UID-055"),
				Balance:    500,
			},
		},
		payments:  make(map[string]model.WalletPayment),
		recharges: make(map[string]model.RechargeRecord),
	}
}

func (f *fakeWalletStore) GetStudentByRfid(rfid string) (*model.StudentWalletAccount, error) {
	return nil, gorm.ErrRecordNotFound
}
func (f *fakeWalletStore) GetStudentByEmail(email string) (*model.StudentWalletAccount, error) {
	return nil, gorm.ErrRecordNotFound
}
func (f *fakeWalletStore) GetStudentById(id string) (*model.StudentWalletAccount, error) {
	return nil, gorm.ErrRecordNotFound
}
func (f *fakeWalletStore) GetStudentByIdOrEmail(query string) (*model.StudentWalletAccount, error) {
	return nil, gorm.ErrRecordNotFound
}
func (f *fakeWalletStore) UpdateStudentBalance(studentID string, newBalance float64) error {
	return nil
}
func (f *fakeWalletStore) CreateStudentWallet(wallet *model.StudentWalletAccount) error {
	return nil
}
func (f *fakeWalletStore) CreateRechargeRecord(record *model.RechargeRecord) error { return nil }
func (f *fakeWalletStore) GetRechargeHistory(studentID string) ([]model.RechargeRecord, error) {
	return nil, nil
}
func (f *fakeWalletStore) GetRechargeSummaryToday() (int, float64, error) { return 0, 0, nil }
func (f *fakeWalletStore) GetNfcRechargesCount() (int, error)             { return 0, nil }
func (f *fakeWalletStore) GetManualRechargesCount() (int, error)          { return 0, nil }
func (f *fakeWalletStore) ListAllStudents() ([]model.StudentWalletAccount, error) {
	return nil, nil
}

func (f *fakeWalletStore) FindStudentForRFID(uid, studentID, name string) (*model.StudentWalletAccount, error) {
	for _, s := range f.students {
		if uid != "" && strings.EqualFold(s.GetRFIDCardID(), uid) {
			copyS := s
			return &copyS, nil
		}
		if studentID != "" && strings.EqualFold(s.StudentID, studentID) {
			copyS := s
			return &copyS, nil
		}
	}
	return nil, repository.ErrWalletNotFound
}

func (f *fakeWalletStore) ChargeOrderOnce(ctx context.Context, studentID, orderID string, amount float64, itemsSummary, deviceID string) (*model.StudentWalletAccount, *model.WalletPayment, bool, error) {
	if existing, ok := f.payments[orderID]; ok {
		s := f.students[existing.StudentID]
		copyP := existing
		return &s, &copyP, true, nil
	}
	s, ok := f.students[studentID]
	if !ok {
		return nil, nil, false, repository.ErrWalletNotFound
	}
	if s.Balance < amount {
		return nil, nil, false, &repository.InsufficientBalanceError{Required: amount, Available: s.Balance}
	}
	atomic.AddInt32(&f.charges, 1)
	prev := s.Balance
	s.Balance = prev - amount
	f.students[studentID] = s
	p := model.WalletPayment{
		ID:              "PAY-" + orderID,
		OrderID:         orderID,
		PaymentRef:      "RFIDPAY-" + orderID,
		StudentID:       s.StudentID,
		StudentEmail:    s.Email,
		RFIDCardID:      s.GetRFIDCardID(),
		DeviceID:        deviceID,
		Amount:          amount,
		PreviousBalance: prev,
		NewBalance:      s.Balance,
		ItemsSummary:    itemsSummary,
		OrderSynced:     false,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	f.payments[orderID] = p
	return &s, &p, false, nil
}

func (f *fakeWalletStore) GetRecentPaymentForStudent(studentID string, within time.Duration) (*model.WalletPayment, error) {
	for _, p := range f.payments {
		if p.StudentID == studentID && time.Since(p.CreatedAt) <= within {
			copyP := p
			return &copyP, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

func (f *fakeWalletStore) MarkPaymentOrderSynced(paymentID string) error {
	for k, p := range f.payments {
		if p.ID == paymentID {
			p.OrderSynced = true
			f.payments[k] = p
		}
	}
	return nil
}

func (f *fakeWalletStore) RecordPaymentSyncFailure(paymentID, syncErr string) error {
	for k, p := range f.payments {
		if p.ID == paymentID {
			p.SyncAttempts++
			p.LastSyncError = syncErr
			f.payments[k] = p
		}
	}
	return nil
}

func (f *fakeWalletStore) ListUnsyncedPayments() ([]model.WalletPayment, error) {
	var out []model.WalletPayment
	for _, p := range f.payments {
		if !p.OrderSynced {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeWalletStore) LinkCardToStudent(ctx context.Context, email, name, phone, studentCode string, forceReplace bool) (*model.StudentWalletAccount, error) {
	code := strings.ToUpper(strings.TrimSpace(studentCode))
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	for _, s := range f.students {
		if (strings.EqualFold(s.StudentID, code) || strings.EqualFold(s.GetRFIDCardID(), code)) && !strings.EqualFold(s.Email, cleanEmail) {
			return nil, repository.ErrCardAlreadyClaimed
		}
	}
	acc := model.StudentWalletAccount{
		StudentID:  code,
		Name:       name,
		Email:      cleanEmail,
		RFIDCardID: &code,
		Phone:      phone,
		Balance:    0,
	}
	f.students[code] = acc
	return &acc, nil
}

func (f *fakeWalletStore) ExecuteRechargeAtomic(ctx context.Context, params repository.RechargeTxParams) (*model.StudentWalletAccount, *model.RechargeRecord, bool, error) {
	if params.IdempotencyKey != "" {
		if rec, ok := f.recharges[params.IdempotencyKey]; ok {
			s := f.students[rec.StudentID]
			copyRec := rec
			return &s, &copyRec, true, nil
		}
	}
	var target *model.StudentWalletAccount
	var key string
	for k, s := range f.students {
		if params.LookupByRFID != "" && strings.EqualFold(s.GetRFIDCardID(), params.LookupByRFID) {
			copyS := s
			target = &copyS
			key = k
			break
		}
		if params.LookupByIDOrMail != "" && (strings.EqualFold(s.StudentID, params.LookupByIDOrMail) || strings.EqualFold(s.Email, params.LookupByIDOrMail)) {
			copyS := s
			target = &copyS
			key = k
			break
		}
	}
	if target == nil {
		return nil, nil, false, repository.ErrWalletNotFound
	}
	prev := target.Balance
	target.Balance = prev + params.Amount
	f.students[key] = *target
	rec := model.RechargeRecord{
		ID:              "RCH-TEST",
		IdempotencyKey:  params.IdempotencyKey,
		StudentID:       target.StudentID,
		StudentName:     target.Name,
		StudentEmail:    target.Email,
		RFIDCardID:      target.GetRFIDCardID(),
		Amount:          params.Amount,
		Method:          params.Method,
		PaymentType:     params.PaymentType,
		PreviousBalance: prev,
		NewBalance:      target.Balance,
		Timestamp:       time.Now(),
		RechargedBy:     params.RechargedBy,
		Status:          "success",
	}
	if params.IdempotencyKey != "" {
		f.recharges[params.IdempotencyKey] = rec
	}
	return target, &rec, false, nil
}

func (f *fakeWalletStore) DeductBalanceAtomic(ctx context.Context, email string, amount float64) error {
	return nil
}

func TestRechargeIdempotencyPreventsDoubleCredit(t *testing.T) {
	store := newFakeWalletStore()
	svc := NewWalletService(store)

	req := model.NfcRechargeRequest{
		RFIDCardID:     "UID-055",
		Amount:         500,
		PaymentType:    "cash",
		RechargedBy:    "Manager",
		IdempotencyKey: "req-double-click-1",
	}

	stu1, rec1, dup1, err := svc.ProcessNfcRecharge(req)
	if err != nil {
		t.Fatalf("unexpected error on 1st recharge: %v", err)
	}
	if dup1 || stu1.Balance != 1000 || rec1.NewBalance != 1000 {
		t.Fatalf("expected balance 1000 and dup=false, got %.2f / %v", stu1.Balance, dup1)
	}

	// Simulate rapid double click with identical IdempotencyKey
	stu2, rec2, dup2, err := svc.ProcessNfcRecharge(req)
	if err != nil {
		t.Fatalf("unexpected error on duplicate recharge: %v", err)
	}
	if !dup2 || stu2.Balance != 1000 || rec2.NewBalance != 1000 {
		t.Fatalf("expected balance unchanged at 1000 and dup=true, got %.2f / %v", stu2.Balance, dup2)
	}
}

func TestLinkCardVerifiesRegisteredUserAndBlocksDuplicateClaim(t *testing.T) {
	userSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email := r.URL.Query().Get("email")
		if email == "surajitsutradhar010@gmail.com" {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id":    "u-1",
				"name":  "Surajit Sutradhar",
				"email": "surajitsutradhar010@gmail.com",
				"phone": "9876543210",
			})
			return
		}
		if email == "other@example.com" {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id":    "u-2",
				"name":  "Other Student",
				"email": "other@example.com",
				"phone": "9999999999",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer userSrv.Close()

	store := &fakeWalletStore{
		students: make(map[string]model.StudentWalletAccount),
		payments: make(map[string]model.WalletPayment),
	}
	svc := NewWalletService(store, WithUserServiceURL(userSrv.URL))

	// 1. Manager links BWU/BTA/23/055 to Surajit's registered account
	acc, err := svc.LinkCard(context.Background(), model.LinkCardRequest{
		Email:       "surajitsutradhar010@gmail.com",
		StudentCode: "bwu/bta/23/055",
	})
	if err != nil {
		t.Fatalf("unexpected error linking card: %v", err)
	}
	if acc.StudentID != "BWU/BTA/23/055" || acc.GetRFIDCardID() != "BWU/BTA/23/055" {
		t.Fatalf("expected normalized code BWU/BTA/23/055, got %s / %s", acc.StudentID, acc.GetRFIDCardID())
	}

	// 2. Attempting to link the same code to a different student must fail with ErrCardAlreadyClaimed
	_, err = svc.LinkCard(context.Background(), model.LinkCardRequest{
		Email:       "other@example.com",
		StudentCode: "BWU/BTA/23/055",
	})
	if !errors.Is(err, repository.ErrCardAlreadyClaimed) {
		t.Fatalf("expected ErrCardAlreadyClaimed, got %v", err)
	}

	// 3. Unregistered email must fail with ErrRegisteredUserNotFound
	_, err = svc.LinkCard(context.Background(), model.LinkCardRequest{
		Email:       "ghost@example.com",
		StudentCode: "BWU/BTA/23/999",
	})
	if !errors.Is(err, ErrRegisteredUserNotFound) {
		t.Fatalf("expected ErrRegisteredUserNotFound, got %v", err)
	}
}

func TestRfidTapBrokerBroadcastsLinkedAndUnlinkedTaps(t *testing.T) {
	store := newFakeWalletStore()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound) // simulate no pending order
	}))
	defer srv.Close()

	svc := NewWalletService(store, WithOrderServiceURL(srv.URL))
	ch, unsub := svc.SubscribeRfidTaps()
	defer unsub()

	// 1. Linked card tap without initialized payment still emits live event
	_, _ = svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{
		DeviceID:  "ESP32-BOX",
		StudentID: "BWU/BTA/23/055",
	})

	select {
	case evt := <-ch:
		if !evt.IsLinked || evt.Outcome != "not_initialized" || evt.StudentCode != "BWU/BTA/23/055" {
			t.Fatalf("unexpected linked tap event: %+v", evt)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for linked live tap event")
	}

	// 2. Unlinked card tap emits unlinked live event
	_, _ = svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{
		DeviceID:  "ESP32-BOX",
		StudentID: "BWU/BTA/23/999",
	})

	select {
	case evt := <-ch:
		if evt.IsLinked || evt.Outcome != "unlinked" || evt.StudentCode != "BWU/BTA/23/999" {
			t.Fatalf("unexpected unlinked tap event: %+v", evt)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for unlinked live tap event")
	}
}

func TestProcessRfidOrderPaymentIdempotencyAndRecovery(t *testing.T) {
	var failMarkPaid atomic.Bool
	failMarkPaid.Store(true)

	var orderPaid atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/api/internal/orders/pending" || r.URL.Path == "/api/internal/orders/DS-TEST01"):
			if orderPaid.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(model.PendingOrderDTO{
				ID:            "DS-TEST01",
				CustomerEmail: "surajitsutradhar010@gmail.com",
				Items:         "Masala Dosa x2",
				Total:         210,
				Status:        "PENDING",
				PaymentStatus: "UNPAID",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/internal/orders/DS-TEST01/mark-paid":
			if failMarkPaid.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			orderPaid.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"alreadyPaid":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store := newFakeWalletStore()
	svc := NewWalletService(store, WithOrderServiceURL(srv.URL))
	if _, err := svc.ArmOrderForRfid(context.Background(), "surajitsutradhar010@gmail.com", "DS-TEST01"); err != nil {
		t.Fatalf("unexpected error arming order: %v", err)
	}

	// 1. First tap succeeds in charging wallet once, even if mark-paid initially fails
	res1, err := svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{
		DeviceID: "ESP32-1",
		UID:      "UID-055",
	})
	if err != nil {
		t.Fatalf("unexpected error on tap 1: %v", err)
	}
	if res1.AlreadyPaid {
		t.Fatalf("expected first tap alreadyPaid=false")
	}
	if res1.Payment.NewBalance != 290 {
		t.Fatalf("expected balance 290, got %.2f", res1.Payment.NewBalance)
	}
	if res1.Payment.OrderSynced {
		t.Fatalf("expected orderSynced=false when mark-paid failed")
	}

	// 2. Second tap while order is still PENDING (unsynced) must NOT deduct again
	res2, err := svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{
		DeviceID: "ESP32-1",
		UID:      "UID-055",
	})
	if err != nil {
		t.Fatalf("unexpected error on tap 2: %v", err)
	}
	if !res2.AlreadyPaid {
		t.Fatalf("expected second tap alreadyPaid=true")
	}
	if atomic.LoadInt32(&store.charges) != 1 {
		t.Fatalf("expected exactly 1 wallet charge, got %d", store.charges)
	}

	// 3. Recovery worker syncs order once order-kitchen-service recovers
	failMarkPaid.Store(false)
	svc.SyncUnsyncedOrderPayments(context.Background())
	if !store.payments["DS-TEST01"].OrderSynced {
		t.Fatalf("expected OrderSynced=true after recovery worker")
	}

	// 4. Third tap right after sync returns recent payment result without double-charging
	res3, err := svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{
		DeviceID: "ESP32-1",
		UID:      "UID-055",
	})
	if err != nil {
		t.Fatalf("unexpected error on tap 3: %v", err)
	}
	if !res3.AlreadyPaid || atomic.LoadInt32(&store.charges) != 1 {
		t.Fatalf("expected alreadyPaid=true and 1 charge total")
	}
}

func TestProcessRfidOrderPaymentInsufficientBalance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(model.PendingOrderDTO{
			ID:            "DS-HIGH",
			CustomerEmail: "surajitsutradhar010@gmail.com",
			Items:         "Feast",
			Total:         999,
			Status:        "PENDING",
			PaymentStatus: "UNPAID",
		})
	}))
	defer srv.Close()

	store := newFakeWalletStore()
	svc := NewWalletService(store, WithOrderServiceURL(srv.URL))
	if _, err := svc.ArmOrderForRfid(context.Background(), "surajitsutradhar010@gmail.com", "DS-HIGH"); err != nil {
		t.Fatalf("unexpected error arming order: %v", err)
	}

	_, err := svc.ProcessRfidOrderPayment(context.Background(), model.RfidScanRequest{UID: "UID-055"})
	if !errors.Is(err, repository.ErrInsufficientBalance) {
		t.Fatalf("expected ErrInsufficientBalance, got %v", err)
	}
	if store.students["BWU/BTA/23/055"].Balance != 500 {
		t.Fatalf("expected balance unchanged at 500, got %.2f", store.students["BWU/BTA/23/055"].Balance)
	}
}

func TestDeskListenModePreventsAutoOrderPayment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(model.PendingOrderDTO{
			ID:            "DS-DESK01",
			CustomerEmail: "surajitsutradhar010@gmail.com",
			Items:         "1x Cold Coffee",
			Total:         120,
			Status:        "PENDING",
			PaymentStatus: "UNPAID",
		})
	}))
	defer srv.Close()

	store := newFakeWalletStore()
	svc := NewWalletService(store, WithOrderServiceURL(srv.URL))
	ctx := context.Background()

	// 1. With desk listen mode ON, tapping a card identifies student without paying pending order
	if err := svc.SetDeskListenMode(ctx, true); err != nil {
		t.Fatalf("unexpected error enabling desk mode: %v", err)
	}
	res1, err := svc.ProcessRfidOrderPayment(ctx, model.RfidScanRequest{UID: "UID-055"})
	if err != nil {
		t.Fatalf("expected desk scan to succeed without payment error, got %v", err)
	}
	if !res1.DeskScanOnly || res1.Payment != nil {
		t.Fatalf("expected DeskScanOnly=true and nil Payment")
	}
	if store.students["BWU/BTA/23/055"].Balance != 500 || atomic.LoadInt32(&store.charges) != 0 {
		t.Fatalf("expected wallet balance untouched at 500 and 0 charges, got %.2f / %d", store.students["BWU/BTA/23/055"].Balance, store.charges)
	}

	// 2. After disabling desk listen mode, without arming an order in My Orders, tapping returns ErrPaymentNotInitialized
	if err := svc.SetDeskListenMode(ctx, false); err != nil {
		t.Fatalf("unexpected error disabling desk mode: %v", err)
	}
	resNoInit, err := svc.ProcessRfidOrderPayment(ctx, model.RfidScanRequest{UID: "UID-055"})
	if !errors.Is(err, ErrPaymentNotInitialized) || resNoInit != nil {
		t.Fatalf("expected ErrPaymentNotInitialized before ArmOrderForRfid, got res=%v err=%v", resNoInit, err)
	}

	// 3. After initializing order payment in My Orders, the same tap pays the armed order
	if _, err := svc.ArmOrderForRfid(ctx, "surajitsutradhar010@gmail.com", "DS-DESK01"); err != nil {
		t.Fatalf("unexpected error arming order: %v", err)
	}
	res2, err := svc.ProcessRfidOrderPayment(ctx, model.RfidScanRequest{UID: "UID-055"})
	if err != nil {
		t.Fatalf("expected payment to succeed after disabling desk mode, got %v", err)
	}
	if res2.DeskScanOnly || res2.Payment == nil || res2.Payment.NewBalance != 380 {
		t.Fatalf("expected balance 380 after order payment")
	}
}

func (f *fakeWalletStore) RecentTransactions(ctx context.Context, email string) ([]model.WalletTransaction, error) {
	return nil, nil
}
