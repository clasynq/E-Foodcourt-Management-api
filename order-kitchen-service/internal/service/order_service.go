package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"order-kitchen-service/internal/model"
	"strings"
	"time"

	"gorm.io/gorm"
)

var (
	ErrInvalidOrderInput = errors.New("invalid order input")
	ErrFoodNotFound      = errors.New("one or more menu items were not found")
	ErrFoodUnavailable   = errors.New("one or more menu items are currently unavailable")
	ErrInsufficientStock = errors.New("insufficient stock for one or more menu items")
	ErrOrderForbidden    = errors.New("order does not belong to the authenticated student")
	ErrOrderNotPayable   = errors.New("order is already paid or cancelled")
)

// OrderStore defines the repository contract used by OrderService.
type OrderStore interface {
	GetActiveOrders() ([]model.Order, error)
	UpdateOrderStatus(id string, status string) error
	FindByID(id string) (*model.Order, error)
	FindByUserCheckout(userID, checkoutID string) (*model.Order, error)
	FindFoodsByIDs(ids []string) ([]model.FoodItem, error)
	CreateOrder(order *model.Order) error
	GetOrdersByStudent(userID, email string) ([]model.Order, error)
	GetPendingUnpaidOrderByEmail(email string) (*model.Order, error)
	GetCashPendingOrders() ([]model.Order, error)
	GetManagerOverview(ctx context.Context) (*model.ManagerOrdersOverviewResponse, error)
	MarkOrderCashPending(ctx context.Context, id string) (*model.Order, error)
	MarkOrderPaid(ctx context.Context, id, paymentRef, paymentMethod string) (*model.Order, bool, error)
}

// OrderService contains business logic operations for processing order creation and status tracking
type OrderService struct {
	repo          OrderStore
	verifyPayment func(context.Context, *model.Order, string) error
}

// NewOrderService initializes and returns a pointer to an OrderService
func NewOrderService(repo OrderStore) *OrderService {
	return &OrderService{repo: repo, verifyPayment: verifyRazorpayPayment}
}

// GetActiveOrders loads paid orders for the kitchen & manager queues.
func (s *OrderService) GetActiveOrders(ctx context.Context) ([]model.Order, error) {
	return s.repo.GetActiveOrders()
}

// UpdateOrderStatus delegates the order status update query to the repository layer after normalizing the status
func (s *OrderService) UpdateOrderStatus(ctx context.Context, id string, status string) error {
	normalized := NormalizeStatus(status)
	switch normalized {
	case "CONFIRMED", "PREPARING", "READY", "COMPLETED", "CANCELLED":
	default:
		return fmt.Errorf("%w: unsupported status %q", ErrInvalidOrderInput, status)
	}
	return s.repo.UpdateOrderStatus(id, normalized)
}

// NormalizeStatus maps frontend statuses (or lowercase equivalents) to the standard backend uppercase statuses
func NormalizeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "pending":
		return "PENDING"
	case "confirmed":
		return "CONFIRMED"
	case "cooking", "preparing":
		return "PREPARING"
	case "ready":
		return "READY"
	case "picked-up", "completed":
		return "COMPLETED"
	case "cancelled", "canceled":
		return "CANCELLED"
	default:
		return strings.ToUpper(strings.TrimSpace(status))
	}
}

// CreateOrder validates items against PostgreSQL menu records, computes authoritative pricing,
// enforces per-user checkoutId idempotency, and saves an unpaid PENDING order.
func (s *OrderService) CreateOrder(ctx context.Context, userID, customerEmail, customerName string, req model.CreateOrderRequest) (*model.Order, bool, error) {
	userID = strings.TrimSpace(userID)
	customerEmail = strings.ToLower(strings.TrimSpace(customerEmail))
	customerName = strings.TrimSpace(customerName)
	checkoutID := strings.TrimSpace(req.CheckoutID)

	if userID == "" || customerEmail == "" {
		return nil, false, fmt.Errorf("%w: authenticated student identity is required", ErrInvalidOrderInput)
	}
	if checkoutID == "" || len(req.Items) == 0 {
		return nil, false, fmt.Errorf("%w: checkoutId and items are required", ErrInvalidOrderInput)
	}
	if customerName == "" {
		customerName = strings.Split(customerEmail, "@")[0]
	}

	// Idempotency check: return existing order if this checkoutId was already processed for this user
	if existing, err := s.repo.FindByUserCheckout(userID, checkoutID); err == nil && existing != nil {
		return existing, true, nil
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}

	// Aggregate quantities per foodId while preserving order
	orderedIDs := make([]string, 0, len(req.Items))
	qtyByID := make(map[string]int, len(req.Items))
	for _, item := range req.Items {
		fid := strings.TrimSpace(item.FoodID)
		if fid == "" || item.Quantity <= 0 {
			return nil, false, fmt.Errorf("%w: each item requires a valid foodId and positive quantity", ErrInvalidOrderInput)
		}
		if _, exists := qtyByID[fid]; !exists {
			orderedIDs = append(orderedIDs, fid)
		}
		qtyByID[fid] += item.Quantity
	}

	foods, err := s.repo.FindFoodsByIDs(orderedIDs)
	if err != nil {
		return nil, false, err
	}
	foodMap := make(map[string]model.FoodItem, len(foods))
	for _, f := range foods {
		foodMap[f.ID] = f
	}

	var subtotal float64
	var totalItemsCount int
	maxPrepTime := 0
	itemLabels := make([]string, 0, len(orderedIDs))
	lineItems := make([]model.OrderLineItem, 0, len(orderedIDs))

	for _, fid := range orderedIDs {
		qty := qtyByID[fid]
		food, ok := foodMap[fid]
		if !ok {
			return nil, false, fmt.Errorf("%w: %s", ErrFoodNotFound, fid)
		}
		if !food.IsAvailable || !food.IsLiveToday {
			return nil, false, fmt.Errorf("%w: %s", ErrFoodUnavailable, food.Name)
		}
		if food.StockCount < qty {
			return nil, false, fmt.Errorf("%w: %s (available: %d)", ErrInsufficientStock, food.Name, food.StockCount)
		}

		subtotal += food.Price * float64(qty)
		totalItemsCount += qty
		if food.PreparationTime > maxPrepTime {
			maxPrepTime = food.PreparationTime
		}

		if qty > 1 {
			itemLabels = append(itemLabels, fmt.Sprintf("%s x%d", food.Name, qty))
		} else {
			itemLabels = append(itemLabels, food.Name)
		}

		lineItems = append(lineItems, model.OrderLineItem{
			FoodID:    food.ID,
			Name:      food.Name,
			Quantity:  qty,
			UnitPrice: food.Price,
		})
	}

	if maxPrepTime <= 0 {
		maxPrepTime = 10
	}

	// Match client GST calculation: 5% rounded to nearest rupee
	tax := math.Round(subtotal * 0.05)
	totalAmount := subtotal + tax

	itemsBytes, err := json.Marshal(lineItems)
	if err != nil {
		return nil, false, err
	}

	priority := strings.ToLower(strings.TrimSpace(req.Priority))
	if priority != "rush" {
		priority = "normal"
	}

	order := model.Order{
		ID:            generateOrderID(),
		UserID:        userID,
		CustomerEmail: customerEmail,
		CustomerName:  customerName,
		CheckoutID:    checkoutID,
		Items:         strings.Join(itemLabels, ", "),
		ItemsJSON:     string(itemsBytes),
		ItemsCount:    totalItemsCount,
		TotalAmount:   totalAmount,
		Status:        "PENDING",
		PaymentStatus: "UNPAID",
		Priority:      priority,
		PrepTime:      maxPrepTime,
		CreatedAt:     time.Now(),
	}

	if err := s.repo.CreateOrder(&order); err != nil {
		// Handle concurrent duplicate checkoutId race condition gracefully
		if existing, lookupErr := s.repo.FindByUserCheckout(userID, checkoutID); lookupErr == nil && existing != nil {
			return existing, true, nil
		}
		return nil, false, err
	}
	return &order, false, nil
}

// GetOrdersByStudent fetches orders belonging to the authenticated student.
func (s *OrderService) GetOrdersByStudent(ctx context.Context, userID, email string) ([]model.Order, error) {
	return s.repo.GetOrdersByStudent(userID, email)
}

// GetPendingUnpaidOrderByEmail fetches the student's most recent unpaid PENDING order for RFID checkout.
func (s *OrderService) GetPendingUnpaidOrderByEmail(ctx context.Context, email string) (*model.Order, error) {
	return s.repo.GetPendingUnpaidOrderByEmail(email)
}

func orderOwnedBy(order *model.Order, userID, email string) bool {
	cleanID := strings.TrimSpace(userID)
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanID != "" && order.UserID == cleanID {
		return true
	}
	if cleanEmail != "" && strings.ToLower(strings.TrimSpace(order.CustomerEmail)) == cleanEmail {
		return true
	}
	return false
}

// CalculateAndInitPayment verifies student ownership and computes the itemized subtotal, 5% GST,
// and total payable amount for an unpaid order before payment method selection.
func (s *OrderService) CalculateAndInitPayment(ctx context.Context, userID, email, orderID string) (*model.OrderPaymentBreakdown, error) {
	order, err := s.repo.FindByID(strings.TrimSpace(orderID))
	if err != nil {
		return nil, err
	}
	if !orderOwnedBy(order, userID, email) {
		return nil, ErrOrderForbidden
	}
	if strings.ToUpper(order.PaymentStatus) == "PAID" || strings.ToUpper(order.Status) != "PENDING" {
		return nil, ErrOrderNotPayable
	}

	var lineItems []model.OrderLineItem
	if order.ItemsJSON != "" {
		_ = json.Unmarshal([]byte(order.ItemsJSON), &lineItems)
	}

	var subtotal float64
	for _, li := range lineItems {
		if li.Quantity > 0 && li.UnitPrice > 0 {
			subtotal += li.UnitPrice * float64(li.Quantity)
		}
	}

	var tax, total float64
	if subtotal > 0 {
		tax = math.Round(subtotal * 0.05)
		total = subtotal + tax
	} else {
		total = order.TotalAmount
		subtotal = math.Round((total/1.05)*100) / 100
		tax = math.Round((total-subtotal)*100) / 100
	}

	return &model.OrderPaymentBreakdown{
		OrderID:       order.ID,
		Items:         order.Items,
		ItemsCount:    order.ItemsCount,
		LineItems:     lineItems,
		Subtotal:      subtotal,
		Tax:           tax,
		Total:         total,
		Status:        order.Status,
		PaymentStatus: order.PaymentStatus,
		PaymentMethod: order.PaymentMethod,
	}, nil
}

// SelectCashPayment marks an unpaid student order as CASH_PENDING for counter cash collection.
func (s *OrderService) SelectCashPayment(ctx context.Context, userID, email, orderID string) (*model.Order, error) {
	order, err := s.repo.FindByID(strings.TrimSpace(orderID))
	if err != nil {
		return nil, err
	}
	if !orderOwnedBy(order, userID, email) {
		return nil, ErrOrderForbidden
	}
	if strings.ToUpper(order.PaymentStatus) == "PAID" || strings.ToUpper(order.Status) != "PENDING" {
		return nil, ErrOrderNotPayable
	}
	return s.repo.MarkOrderCashPending(ctx, order.ID)
}

// PayOrderOnline transitions an unpaid student order to PAID/CONFIRMED after Razorpay capture.
func (s *OrderService) PayOrderOnline(ctx context.Context, userID, email, orderID, paymentID string) (*model.Order, bool, error) {
	cleanPayID := strings.TrimSpace(paymentID)
	if cleanPayID == "" {
		return nil, false, fmt.Errorf("%w: paymentId is required", ErrInvalidOrderInput)
	}
	order, err := s.repo.FindByID(strings.TrimSpace(orderID))
	if err != nil {
		return nil, false, err
	}
	if !orderOwnedBy(order, userID, email) {
		return nil, false, ErrOrderForbidden
	}
	if order.PaymentStatus == "PAID" && order.PaymentMethod == "RAZORPAY" && order.PaymentRef == cleanPayID {
		return order, true, nil
	}
	if err := s.verifyPayment(ctx, order, cleanPayID); err != nil {
		return nil, false, err
	}
	return s.repo.MarkOrderPaid(ctx, order.ID, cleanPayID, "RAZORPAY")
}

// GetInternalOrderForPayment validates an armed order lookup for RFID wallet checkout.
func (s *OrderService) GetInternalOrderForPayment(ctx context.Context, orderID, email string) (*model.Order, error) {
	order, err := s.repo.FindByID(strings.TrimSpace(orderID))
	if err != nil {
		return nil, err
	}
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail != "" && strings.ToLower(strings.TrimSpace(order.CustomerEmail)) != cleanEmail {
		return nil, gorm.ErrRecordNotFound
	}
	if strings.ToUpper(order.PaymentStatus) == "PAID" || strings.ToUpper(order.Status) != "PENDING" {
		return nil, gorm.ErrRecordNotFound
	}
	return order, nil
}

// GetCashPendingOrders loads orders waiting for manager cash collection.
func (s *OrderService) GetCashPendingOrders(ctx context.Context) ([]model.Order, error) {
	return s.repo.GetCashPendingOrders()
}

// GetManagerOverview loads aggregated daily metrics and live orders for manager-dashboard.
func (s *OrderService) GetManagerOverview(ctx context.Context) (*model.ManagerOrdersOverviewResponse, error) {
	return s.repo.GetManagerOverview(ctx)
}

// ConfirmCashOrder confirms counter cash collection and sends the order to the kitchen queue.
func (s *OrderService) ConfirmCashOrder(ctx context.Context, orderID string) (*model.Order, bool, error) {
	id := strings.TrimSpace(orderID)
	if id == "" {
		return nil, false, fmt.Errorf("%w: order id is required", ErrInvalidOrderInput)
	}
	return s.repo.MarkOrderPaid(ctx, id, "CASH-"+id, "CASH")
}

// MarkOrderPaid transitions an unpaid PENDING order to PAID + CONFIRMED idempotently.
func (s *OrderService) MarkOrderPaid(ctx context.Context, id, paymentRef, paymentMethod string) (*model.Order, bool, error) {
	if !strings.EqualFold(strings.TrimSpace(paymentMethod), "CARD") {
		return nil, false, fmt.Errorf("%w: internal settlement requires CARD", ErrInvalidOrderInput)
	}
	if strings.TrimSpace(paymentRef) == "" {
		return nil, false, fmt.Errorf("%w: paymentRef is required", ErrInvalidOrderInput)
	}
	return s.repo.MarkOrderPaid(ctx, id, strings.TrimSpace(paymentRef), paymentMethod)
}

func generateOrderID() string {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("DS-%06d", time.Now().UnixNano()%1000000)
	}
	return "DS-" + strings.ToUpper(hex.EncodeToString(b))
}
