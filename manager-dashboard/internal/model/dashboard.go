package model

import (
	"time"
)

// InventoryItem represents raw kitchen ingredients
type InventoryItem struct {
	ID            string    `gorm:"primaryKey;type:varchar(50)" json:"id"`
	Name          string    `gorm:"type:varchar(100);not null" json:"name"`
	Category      string    `gorm:"type:varchar(100)" json:"category"`
	CurrentStock  float64   `gorm:"type:decimal(10,2);not null" json:"currentStock"`
	MinStock      float64   `gorm:"type:decimal(10,2);not null" json:"minStock"`
	MaxStock      float64   `gorm:"type:decimal(10,2);not null" json:"maxStock"`
	Unit          string    `gorm:"type:varchar(20);not null" json:"unit"`
	Status        string    `gorm:"type:varchar(20)" json:"status"` // "In Stock", "Low Stock", "Out of Stock"
	LastRestocked time.Time `json:"lastRestocked"`
	Notes         string    `gorm:"type:text" json:"notes"`
}

// LocalOrder summarizes an order row for manager dashboard views and fallbacks
type LocalOrder struct {
	ID            string    `gorm:"primaryKey;type:varchar(50)" json:"id"`
	CustomerName  string    `gorm:"type:varchar(100);not null" json:"customer"`
	ItemsCount    int       `gorm:"not null" json:"items"`
	ItemsSummary  string    `gorm:"-" json:"itemsSummary,omitempty"`
	TotalAmount   float64   `gorm:"type:decimal(10,2);not null" json:"total"`
	Status        string    `gorm:"type:varchar(50);not null" json:"status"` // "PENDING", "CONFIRMED", "PREPARING", "READY", "COMPLETED"
	PaymentStatus string    `gorm:"-" json:"paymentStatus,omitempty"`
	PaymentMethod string    `gorm:"-" json:"paymentMethod,omitempty"`
	Priority      string    `gorm:"type:varchar(20);not null" json:"priority"` // "normal", "rush"
	PrepTime      int       `gorm:"not null" json:"prepTime"`                  // in minutes
	CreatedAt     time.Time `json:"createdAt"`
}

// ExternalOrdersOverviewDTO mirrors GET /api/internal/orders/overview on order-kitchen-service.
type ExternalOrdersOverviewDTO struct {
	TodayOrders       int64        `json:"todayOrders"`
	TodayAllOrders    int64        `json:"todayAllOrders"`
	TodayRevenue      float64      `json:"todayRevenue"`
	TodayAvgPrep      float64      `json:"todayAvgPrep"`
	YesterdayOrders   int64        `json:"yesterdayOrders"`
	YesterdayRevenue  float64      `json:"yesterdayRevenue"`
	YesterdayAvgPrep  float64      `json:"yesterdayAvgPrep"`
	PendingOrders     []LocalOrder `json:"pendingOrders"`
	LowStockFoodNames []string     `json:"lowStockFoodNames"`
}

// StatsCard represents a widget block on the dashboard UI
type StatsCard struct {
	Title  string `json:"title"`
	Value  string `json:"value"`
	Change string `json:"change"`
	Icon   string `json:"icon"` // E.g., "orders", "revenue", "prep_time", "users"
}

// LowInventoryAlert contains low stock formatting
type LowInventoryAlert struct {
	Message string   `json:"message"`
	Items   []string `json:"items"`
}

// ManagerOverviewResponse is the complete payload for GET /api/manager/overview
type ManagerOverviewResponse struct {
	Stats             []StatsCard        `json:"stats"`
	PendingOrders     []LocalOrder       `json:"pendingOrders"`
	LowInventoryAlert *LowInventoryAlert `json:"lowInventoryAlert,omitempty"`
}
