package service

import (
	"context"
	"errors"
	"order-kitchen-service/internal/model"
	"testing"
	"time"

	"gorm.io/gorm"
)

type fakeOrderStore struct {
	foods           map[string]model.FoodItem
	ordersByID      map[string]model.Order
	ordersByCheck   map[string]string
	pendingByEmail  map[string]model.Order
	createCallCount int
}

func newFakeOrderStore() *fakeOrderStore {
	return &fakeOrderStore{
		foods: map[string]model.FoodItem{
			"food-1": {
				ID:              "food-1",
				Name:            "Masala Dosa",
				Price:           80,
				PreparationTime: 12,
				IsAvailable:     true,
				IsLiveToday:     true,
				StockCount:      20,
			},
			"food-2": {
				ID:              "food-2",
				Name:            "Filter Coffee",
				Price:           40,
				PreparationTime: 5,
				IsAvailable:     true,
				IsLiveToday:     true,
				StockCount:      15,
			},
		},
		ordersByID:     make(map[string]model.Order),
		ordersByCheck:  make(map[string]string),
		pendingByEmail: make(map[string]model.Order),
	}
}

func (f *fakeOrderStore) GetActiveOrders() ([]model.Order, error) {
	var out []model.Order
	for _, o := range f.ordersByID {
		if o.PaymentStatus == "PAID" && o.Status != "PENDING" {
			out = append(out, o)
		}
	}
	return out, nil
}

func (f *fakeOrderStore) UpdateOrderStatus(id string, status string) error {
	o, ok := f.ordersByID[id]
	if !ok {
		return gorm.ErrRecordNotFound
	}
	o.Status = status
	f.ordersByID[id] = o
	return nil
}

func (f *fakeOrderStore) FindByID(id string) (*model.Order, error) {
	o, ok := f.ordersByID[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return &o, nil
}

func (f *fakeOrderStore) FindByUserCheckout(userID, checkoutID string) (*model.Order, error) {
	key := userID + ":" + checkoutID
	id, ok := f.ordersByCheck[key]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	o := f.ordersByID[id]
	return &o, nil
}

func (f *fakeOrderStore) FindFoodsByIDs(ids []string) ([]model.FoodItem, error) {
	var out []model.FoodItem
	for _, id := range ids {
		if item, ok := f.foods[id]; ok {
			out = append(out, item)
		}
	}
	return out, nil
}

func (f *fakeOrderStore) CreateOrder(order *model.Order) error {
	f.createCallCount++
	f.ordersByID[order.ID] = *order
	f.ordersByCheck[order.UserID+":"+order.CheckoutID] = order.ID
	return nil
}

func (f *fakeOrderStore) GetOrdersByStudent(userID, email string) ([]model.Order, error) {
	var out []model.Order
	for _, o := range f.ordersByID {
		if (userID != "" && o.UserID == userID) || (email != "" && o.CustomerEmail == email) {
			out = append(out, o)
		}
	}
	return out, nil
}

func (f *fakeOrderStore) GetPendingUnpaidOrderByEmail(email string) (*model.Order, error) {
	o, ok := f.pendingByEmail[email]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return &o, nil
}

func (f *fakeOrderStore) GetCashPendingOrders() ([]model.Order, error) {
	var out []model.Order
	for _, o := range f.ordersByID {
		if o.Status == "PENDING" && o.PaymentStatus == "CASH_PENDING" {
			out = append(out, o)
		}
	}
	return out, nil
}

func (f *fakeOrderStore) GetManagerOverview(ctx context.Context) (*model.ManagerOrdersOverviewResponse, error) {
	return &model.ManagerOrdersOverviewResponse{}, nil
}

func (f *fakeOrderStore) MarkOrderCashPending(ctx context.Context, id string) (*model.Order, error) {
	o, ok := f.ordersByID[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	o.PaymentStatus = "CASH_PENDING"
	o.PaymentMethod = "CASH"
	f.ordersByID[id] = o
	return &o, nil
}

func (f *fakeOrderStore) MarkOrderPaid(ctx context.Context, id, paymentRef, paymentMethod string) (*model.Order, bool, error) {
	o, ok := f.ordersByID[id]
	if !ok {
		return nil, false, gorm.ErrRecordNotFound
	}
	if o.PaymentStatus == "PAID" && o.PaymentRef == paymentRef {
		return &o, true, nil
	}
	now := time.Now()
	if paymentMethod == "" {
		paymentMethod = "CARD"
	}
	o.PaymentStatus = "PAID"
	o.PaymentMethod = paymentMethod
	o.PaymentRef = paymentRef
	o.PaidAt = &now
	if o.Status == "PENDING" {
		o.Status = "CONFIRMED"
	}
	f.ordersByID[id] = o
	return &o, false, nil
}

func TestCreateOrderComputesServerTotalAndIdempotency(t *testing.T) {
	store := newFakeOrderStore()
	svc := NewOrderService(store)

	req := model.CreateOrderRequest{
		CheckoutID: "chk-123",
		Items: []model.CreateOrderItemRequest{
			{FoodID: "food-1", Quantity: 2}, // 2 * 80 = 160
			{FoodID: "food-2", Quantity: 1}, // 1 * 40 = 40
		},
	}

	// Subtotal = 200, 5% GST = 10 -> Total = 210
	order, existing, err := svc.CreateOrder(context.Background(), "user-uuid-1", "Student@Example.com", "Surajit", req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if existing {
		t.Fatalf("expected new order, got existing=true")
	}
	if order.Status != "PENDING" || order.PaymentStatus != "UNPAID" {
		t.Fatalf("expected PENDING/UNPAID, got %s/%s", order.Status, order.PaymentStatus)
	}
	if order.TotalAmount != 210 {
		t.Fatalf("expected total 210, got %.2f", order.TotalAmount)
	}
	if order.ItemsCount != 3 || order.PrepTime != 12 {
		t.Fatalf("expected itemsCount=3, prepTime=12, got %d, %d", order.ItemsCount, order.PrepTime)
	}
	if order.CustomerEmail != "student@example.com" {
		t.Fatalf("expected lowercased customer email, got %q", order.CustomerEmail)
	}

	// Retry with same checkoutId for same user -> must return same order without creating another
	order2, existing2, err := svc.CreateOrder(context.Background(), "user-uuid-1", "student@example.com", "Surajit", req)
	if err != nil {
		t.Fatalf("unexpected error on retry: %v", err)
	}
	if !existing2 {
		t.Fatalf("expected existing=true on idempotent retry")
	}
	if order2.ID != order.ID {
		t.Fatalf("expected same order ID %s, got %s", order.ID, order2.ID)
	}
	if store.createCallCount != 1 {
		t.Fatalf("expected CreateOrder called once, got %d", store.createCallCount)
	}
}

func TestCreateOrderRejectsUnavailableOrMissingFood(t *testing.T) {
	store := newFakeOrderStore()
	svc := NewOrderService(store)

	_, _, err := svc.CreateOrder(context.Background(), "u1", "a@b.com", "A", model.CreateOrderRequest{
		CheckoutID: "chk-missing",
		Items:      []model.CreateOrderItemRequest{{FoodID: "does-not-exist", Quantity: 1}},
	})
	if !errors.Is(err, ErrFoodNotFound) {
		t.Fatalf("expected ErrFoodNotFound, got %v", err)
	}

	item := store.foods["food-1"]
	item.StockCount = 1
	store.foods["food-1"] = item
	_, _, err = svc.CreateOrder(context.Background(), "u1", "a@b.com", "A", model.CreateOrderRequest{
		CheckoutID: "chk-stock",
		Items:      []model.CreateOrderItemRequest{{FoodID: "food-1", Quantity: 2}},
	})
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("expected ErrInsufficientStock, got %v", err)
	}
}

func TestCalculateAndPayOrderFlows(t *testing.T) {
	store := newFakeOrderStore()
	svc := NewOrderService(store)
	ctx := context.Background()

	order, _, err := svc.CreateOrder(ctx, "u-1", "student@example.com", "Surajit", model.CreateOrderRequest{
		CheckoutID: "chk-pay-flow",
		Items:      []model.CreateOrderItemRequest{{FoodID: "food-1", Quantity: 1}}, // 80 + 4 = 84
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	breakdown, err := svc.CalculateAndInitPayment(ctx, "u-1", "student@example.com", order.ID)
	if err != nil {
		t.Fatalf("unexpected init payment error: %v", err)
	}
	if breakdown.Subtotal != 80 || breakdown.Tax != 4 || breakdown.Total != 84 {
		t.Fatalf("expected 80/4/84, got %.2f/%.2f/%.2f", breakdown.Subtotal, breakdown.Tax, breakdown.Total)
	}

	// Select cash
	cashOrder, err := svc.SelectCashPayment(ctx, "u-1", "student@example.com", order.ID)
	if err != nil {
		t.Fatalf("unexpected cash select error: %v", err)
	}
	if cashOrder.PaymentStatus != "CASH_PENDING" || cashOrder.PaymentMethod != "CASH" {
		t.Fatalf("expected CASH_PENDING/CASH, got %s/%s", cashOrder.PaymentStatus, cashOrder.PaymentMethod)
	}

	svc.verifyPayment = func(context.Context, *model.Order, string) error { return nil }
	// Switch to online Razorpay capture
	paidOrder, _, err := svc.PayOrderOnline(ctx, "u-1", "student@example.com", order.ID, "pay_razorpay_123")
	if err != nil {
		t.Fatalf("unexpected online pay error: %v", err)
	}
	if paidOrder.PaymentStatus != "PAID" || paidOrder.PaymentMethod != "RAZORPAY" || paidOrder.Status != "CONFIRMED" {
		t.Fatalf("expected PAID/RAZORPAY/CONFIRMED, got %s/%s/%s", paidOrder.PaymentStatus, paidOrder.PaymentMethod, paidOrder.Status)
	}
}
