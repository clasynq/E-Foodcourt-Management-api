package repository

import (
	"context"
	"encoding/json"
	"errors"
	"order-kitchen-service/internal/model"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrOrderNotFound     = errors.New("order not found")
	ErrOrderUnpaid       = errors.New("order must be paid via RFID before kitchen preparation")
	ErrOrderAlreadyPaid  = errors.New("order already paid with a different payment reference")
	ErrInvalidTransition = errors.New("invalid order status transition")
)

// OrderRepository handles all database interactions for the Order model using GORM
type OrderRepository struct {
	db *gorm.DB
}

// NewOrderRepository initializes and returns a pointer to an OrderRepository
func NewOrderRepository(db *gorm.DB) *OrderRepository {
	return &OrderRepository{db: db}
}

// GetActiveOrders queries PostgreSQL for paid kitchen orders in:
// "CONFIRMED", "PREPARING", "READY", or "COMPLETED", excluding unpaid PENDING orders.
func (r *OrderRepository) GetActiveOrders() ([]model.Order, error) {
	var orders []model.Order
	err := r.db.Where("payment_status = ? AND status IN (?)", "PAID", []string{"CONFIRMED", "PREPARING", "READY", "COMPLETED"}).
		Order("created_at desc").
		Find(&orders).Error
	return orders, err
}

// FindByID retrieves a single order by its primary key ID.
func (r *OrderRepository) FindByID(id string) (*model.Order, error) {
	var order model.Order
	if err := r.db.Where("id = ?", id).First(&order).Error; err != nil {
		return nil, err
	}
	return &order, nil
}

// FindByUserCheckout looks up an existing order for an idempotent checkout attempt.
func (r *OrderRepository) FindByUserCheckout(userID, checkoutID string) (*model.Order, error) {
	var order model.Order
	err := r.db.Where("user_id = ? AND checkout_id = ?", userID, checkoutID).First(&order).Error
	if err != nil {
		return nil, err
	}
	return &order, nil
}

// FindFoodsByIDs retrieves menu items matching the provided IDs.
func (r *OrderRepository) FindFoodsByIDs(ids []string) ([]model.FoodItem, error) {
	var foods []model.FoodItem
	if len(ids) == 0 {
		return foods, nil
	}
	err := r.db.Where("id IN ?", ids).Find(&foods).Error
	return foods, err
}

// UpdateOrderStatus updates the status string for a paid order identified by ID.
func (r *OrderRepository) UpdateOrderStatus(id string, status string) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		var order model.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOrderNotFound
			}
			return err
		}

		if strings.ToUpper(order.PaymentStatus) != "PAID" && status != "CANCELLED" {
			return ErrOrderUnpaid
		}

		return tx.Model(&order).Update("status", status).Error
	})
}

// CreateOrder inserts a new order record into the database.
func (r *OrderRepository) CreateOrder(order *model.Order) error {
	return r.db.Create(order).Error
}

// GetOrdersByStudent queries orders placed by a specific authenticated student.
func (r *OrderRepository) GetOrdersByStudent(userID, email string) ([]model.Order, error) {
	var orders []model.Order
	query := r.db.Order("created_at desc")
	cleanEmail := strings.ToLower(strings.TrimSpace(email))

	switch {
	case userID != "" && cleanEmail != "":
		query = query.Where("user_id = ? OR LOWER(customer_email) = ?", userID, cleanEmail)
	case userID != "":
		query = query.Where("user_id = ?", userID)
	case cleanEmail != "":
		query = query.Where("LOWER(customer_email) = ?", cleanEmail)
	default:
		return []model.Order{}, nil
	}

	err := query.Find(&orders).Error
	return orders, err
}

// GetPendingUnpaidOrderByEmail fetches the most recent PENDING & UNPAID order for a student email.
func (r *OrderRepository) GetPendingUnpaidOrderByEmail(email string) (*model.Order, error) {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	if cleanEmail == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var order model.Order
	err := r.db.Where("LOWER(customer_email) = ? AND status = ? AND payment_status IN ?", cleanEmail, "PENDING", []string{"UNPAID", "CASH_PENDING"}).
		Order("created_at desc").
		First(&order).Error
	if err != nil {
		return nil, err
	}
	return &order, nil
}

// GetCashPendingOrders returns orders where a student chose Cash at the counter and awaits manager collection.
func (r *OrderRepository) GetCashPendingOrders() ([]model.Order, error) {
	var orders []model.Order
	err := r.db.Where("status = ? AND payment_status = ?", "PENDING", "CASH_PENDING").
		Order("created_at desc").
		Find(&orders).Error
	return orders, err
}

// GetManagerOverview computes live daily stats, active/pending orders, and low-stock menu items from PostgreSQL.
func (r *OrderRepository) GetManagerOverview(ctx context.Context) (*model.ManagerOrdersOverviewResponse, error) {
	now := time.Now()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	startOfYesterday := startOfDay.Add(-24 * time.Hour)

	var todayPaidOrders int64
	var todayAllOrders int64
	var todayRevenue float64
	var todayAvgPrep float64

	db := r.db.WithContext(ctx)

	if err := db.Model(&model.Order{}).
		Where("created_at >= ? AND status != ?", startOfDay, "CANCELLED").
		Count(&todayAllOrders).Error; err != nil {
		return nil, err
	}

	if err := db.Model(&model.Order{}).
		Where("created_at >= ? AND payment_status = ? AND status != ?", startOfDay, "PAID", "CANCELLED").
		Count(&todayPaidOrders).Error; err != nil {
		return nil, err
	}

	db.Model(&model.Order{}).
		Where("created_at >= ? AND payment_status = ? AND status != ?", startOfDay, "PAID", "CANCELLED").
		Select("COALESCE(SUM(total_amount), 0)").
		Row().
		Scan(&todayRevenue)

	db.Model(&model.Order{}).
		Where("created_at >= ? AND payment_status = ? AND status != ?", startOfDay, "PAID", "CANCELLED").
		Select("COALESCE(AVG(NULLIF(prep_time, 0)), 0)").
		Row().
		Scan(&todayAvgPrep)

	var yesterdayPaidOrders int64
	var yesterdayRevenue float64
	var yesterdayAvgPrep float64

	if err := db.Model(&model.Order{}).
		Where("created_at >= ? AND created_at < ? AND payment_status = ? AND status != ?", startOfYesterday, startOfDay, "PAID", "CANCELLED").
		Count(&yesterdayPaidOrders).Error; err != nil {
		return nil, err
	}

	db.Model(&model.Order{}).
		Where("created_at >= ? AND created_at < ? AND payment_status = ? AND status != ?", startOfYesterday, startOfDay, "PAID", "CANCELLED").
		Select("COALESCE(SUM(total_amount), 0)").
		Row().
		Scan(&yesterdayRevenue)

	db.Model(&model.Order{}).
		Where("created_at >= ? AND created_at < ? AND payment_status = ? AND status != ?", startOfYesterday, startOfDay, "PAID", "CANCELLED").
		Select("COALESCE(AVG(NULLIF(prep_time, 0)), 0)").
		Row().
		Scan(&yesterdayAvgPrep)

	var activeOrders []model.Order
	if err := db.Where("status IN ?", []string{"PENDING", "CONFIRMED", "PREPARING", "READY"}).
		Order("created_at desc").
		Limit(25).
		Find(&activeOrders).Error; err != nil {
		return nil, err
	}

	pendingItems := make([]model.ManagerOrderOverviewItem, 0, len(activeOrders))
	for _, o := range activeOrders {
		pendingItems = append(pendingItems, model.ManagerOrderOverviewItem{
			ID:            o.ID,
			Customer:      o.CustomerName,
			Items:         o.ItemsCount,
			ItemsSummary:  o.Items,
			Total:         o.TotalAmount,
			Status:        o.Status,
			PaymentStatus: o.PaymentStatus,
			PaymentMethod: o.PaymentMethod,
			Priority:      o.Priority,
			PrepTime:      o.PrepTime,
			CreatedAt:     o.CreatedAt,
		})
	}

	var lowStockFoods []model.FoodItem
	_ = db.Where("stock_count <= ?", 5).Order("stock_count asc").Find(&lowStockFoods).Error
	lowNames := make([]string, 0, len(lowStockFoods))
	for _, f := range lowStockFoods {
		lowNames = append(lowNames, f.Name)
	}

	return &model.ManagerOrdersOverviewResponse{
		TodayOrders:       todayPaidOrders,
		TodayAllOrders:    todayAllOrders,
		TodayRevenue:      todayRevenue,
		TodayAvgPrep:      todayAvgPrep,
		YesterdayOrders:   yesterdayPaidOrders,
		YesterdayRevenue:  yesterdayRevenue,
		YesterdayAvgPrep:  yesterdayAvgPrep,
		PendingOrders:     pendingItems,
		LowStockFoodNames: lowNames,
	}, nil
}

// MarkOrderCashPending records that a student selected Cash payment at the counter for an unpaid order.
func (r *OrderRepository) MarkOrderCashPending(ctx context.Context, id string) (*model.Order, error) {
	var resultOrder model.Order
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order model.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOrderNotFound
			}
			return err
		}
		if strings.ToUpper(order.PaymentStatus) == "PAID" {
			return ErrOrderAlreadyPaid
		}
		if strings.ToUpper(order.Status) != "PENDING" {
			return ErrInvalidTransition
		}

		updates := map[string]interface{}{
			"payment_status": "CASH_PENDING",
			"payment_method": "CASH",
		}
		if err := tx.Model(&order).Updates(updates).Error; err != nil {
			return err
		}
		order.PaymentStatus = "CASH_PENDING"
		order.PaymentMethod = "CASH"
		resultOrder = order
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resultOrder, nil
}

// MarkOrderPaid atomically marks an unpaid PENDING order as PAID and CONFIRMED (ready for chef queue).
// Repeated calls with the same paymentRef are idempotent and return alreadyPaid=true.
func (r *OrderRepository) MarkOrderPaid(ctx context.Context, id, paymentRef, paymentMethod string) (*model.Order, bool, error) {
	var resultOrder model.Order
	var alreadyPaid bool

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order model.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).First(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOrderNotFound
			}
			return err
		}

		if strings.ToUpper(order.PaymentStatus) == "PAID" {
			if order.PaymentRef == paymentRef && strings.EqualFold(order.PaymentMethod, paymentMethod) {
				resultOrder = order
				alreadyPaid = true
				return nil
			}
			return ErrOrderAlreadyPaid
		}

		if order.Status != "PENDING" || (paymentMethod == "CASH" && (order.PaymentStatus != "CASH_PENDING" || order.PaymentMethod != "CASH")) {
			return ErrInvalidTransition
		}
		now := time.Now()
		nextStatus := order.Status
		if strings.ToUpper(order.Status) == "PENDING" {
			nextStatus = "CONFIRMED"
		}

		method := strings.ToUpper(strings.TrimSpace(paymentMethod))
		if method == "" {
			method = "CARD"
		}

		updates := map[string]interface{}{
			"payment_status": "PAID",
			"payment_method": method,
			"payment_ref":    paymentRef,
			"paid_at":        now,
			"status":         nextStatus,
		}
		if err := tx.Model(&order).Updates(updates).Error; err != nil {
			return err
		}

		order.PaymentStatus = "PAID"
		order.PaymentMethod = method
		order.PaymentRef = paymentRef
		order.PaidAt = &now
		order.Status = nextStatus

		// Decrement food stock for validated line items when paid
		if order.ItemsJSON != "" {
			var lineItems []model.OrderLineItem
			if err := json.Unmarshal([]byte(order.ItemsJSON), &lineItems); err == nil {
				for _, li := range lineItems {
					if li.FoodID == "" || li.Quantity <= 0 {
						continue
					}
					var food model.FoodItem
					if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", li.FoodID).First(&food).Error; err == nil {
						newStock := food.StockCount - li.Quantity
						if newStock < 0 {
							newStock = 0
						}
						_ = tx.Model(&food).Updates(map[string]interface{}{
							"stock_count":  newStock,
							"is_available": newStock > 0,
							"sold_count":   food.SoldCount + li.Quantity,
						}).Error
					}
				}
			}
		}

		resultOrder = order
		return nil
	})

	if err != nil {
		return nil, false, err
	}
	return &resultOrder, alreadyPaid, nil
}
