package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"manager-dashboard/internal/model"

	"github.com/redis/go-redis/v9"
)

// DashboardStore defines persistence methods needed by DashboardService.
type DashboardStore interface {
	GetLowStockItems() ([]model.InventoryItem, error)
	GetPendingAndPreparingOrders() ([]model.LocalOrder, error)
	GetTodayStats() (int64, float64, float64, error)
	GetYesterdayStats() (int64, float64, float64, error)
	ListInventoryItems() ([]model.InventoryItem, error)
	FindInventoryByID(id string) (*model.InventoryItem, error)
	CreateInventoryItem(item *model.InventoryItem) error
	UpdateInventoryItem(id string, updates map[string]interface{}) error
	DeleteInventoryItem(id string) error
}

type DashboardService struct {
	repo            DashboardStore
	rdb             *redis.Client
	httpClient      *http.Client
	orderServiceURL string
	userServiceURL  string
}

func NewDashboardService(repo DashboardStore, rdb *redis.Client, opts ...func(*DashboardService)) *DashboardService {
	orderURL := strings.TrimRight(os.Getenv("ORDER_KITCHEN_SERVICE_URL"), "/")
	if orderURL == "" {
		orderURL = "http://localhost:8084"
	}
	userURL := strings.TrimRight(os.Getenv("USER_SERVICE_URL"), "/")
	if userURL == "" {
		userURL = "http://localhost:8081"
	}
	s := &DashboardService{
		repo:            repo,
		rdb:             rdb,
		httpClient:      &http.Client{Timeout: 3 * time.Second},
		orderServiceURL: orderURL,
		userServiceURL:  userURL,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func WithOrderServiceURL(url string) func(*DashboardService) {
	return func(s *DashboardService) {
		s.orderServiceURL = strings.TrimRight(url, "/")
	}
}

func WithUserServiceURL(url string) func(*DashboardService) {
	return func(s *DashboardService) {
		s.userServiceURL = strings.TrimRight(url, "/")
	}
}

func (s *DashboardService) fetchExternalOrdersOverview(ctx context.Context) (*model.ExternalOrdersOverviewDTO, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.orderServiceURL+"/api/internal/orders/overview", nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("order-kitchen-service returned status %d", resp.StatusCode)
	}
	var out model.ExternalOrdersOverviewDTO
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *DashboardService) fetchRegisteredStudentsCount(ctx context.Context) (int64, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.userServiceURL+"/api/internal/users/students", nil)
	if err != nil {
		return 0, false
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	var list []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return 0, false
	}
	return int64(len(list)), true
}

func (s *DashboardService) GetOverview(ctx context.Context) (*model.ManagerOverviewResponse, error) {
	var (
		pending          []model.LocalOrder
		todayCount       int64
		todayAllOrders   int64
		todayRevenue     float64
		todayAvgPrep     float64
		yesterdayCount   int64
		yesterdayRevenue float64
		yesterdayAvgPrep float64
		extraLowStock    []string
	)

	// 1. Prefer live order metrics from order-kitchen-service; fall back to local table if unavailable
	if ext, extErr := s.fetchExternalOrdersOverview(ctx); extErr == nil && ext != nil {
		pending = ext.PendingOrders
		todayCount = ext.TodayOrders
		todayAllOrders = ext.TodayAllOrders
		todayRevenue = ext.TodayRevenue
		todayAvgPrep = ext.TodayAvgPrep
		yesterdayCount = ext.YesterdayOrders
		yesterdayRevenue = ext.YesterdayRevenue
		yesterdayAvgPrep = ext.YesterdayAvgPrep
		extraLowStock = ext.LowStockFoodNames
	} else {
		var err error
		pending, err = s.repo.GetPendingAndPreparingOrders()
		if err != nil {
			return nil, err
		}
		todayCount, todayRevenue, todayAvgPrep, err = s.repo.GetTodayStats()
		if err != nil {
			return nil, err
		}
		todayAllOrders = todayCount
		yesterdayCount, yesterdayRevenue, yesterdayAvgPrep, err = s.repo.GetYesterdayStats()
		if err != nil {
			return nil, err
		}
	}

	// 2. Fetch low inventory from manager inventory & combine with low-stock menu items
	lowStockItems, err := s.repo.GetLowStockItems()
	if err != nil {
		return nil, err
	}

	// 3. Compile low inventory warning messages without duplicates
	var alert *model.LowInventoryAlert
	seenLow := make(map[string]bool)
	var names []string
	for _, item := range lowStockItems {
		key := strings.ToLower(strings.TrimSpace(item.Name))
		if key != "" && !seenLow[key] {
			seenLow[key] = true
			names = append(names, item.Name)
		}
	}
	for _, name := range extraLowStock {
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" && !seenLow[key] {
			seenLow[key] = true
			names = append(names, name)
		}
	}

	if len(names) > 0 {
		var alertMsg string
		if len(names) == 1 {
			alertMsg = fmt.Sprintf("%s is running low. Consider restocking before dinner rush.", names[0])
		} else if len(names) == 2 {
			alertMsg = fmt.Sprintf("%s and %s are running low. Consider restocking before dinner rush.", names[0], names[1])
		} else {
			lastIdx := len(names) - 1
			alertMsg = fmt.Sprintf("%s, and %s are running low. Consider restocking before dinner rush.",
				strings.Join(names[:lastIdx], ", "), names[lastIdx])
		}

		alert = &model.LowInventoryAlert{
			Message: alertMsg,
			Items:   names,
		}
	}

	// 4. Query active/registered users (user-service students + Redis sessions)
	redisUsersCount := s.getActiveUsers(ctx)
	registeredStudentsCount, hasUsersSvc := s.fetchRegisteredStudentsCount(ctx)
	activeUsersCount := redisUsersCount
	if hasUsersSvc && registeredStudentsCount > activeUsersCount {
		activeUsersCount = registeredStudentsCount
	}
	yesterdayActiveUsers := s.getYesterdayActiveUsers(ctx)

	// Calculate changes dynamically
	countChange := s.calculatePctChange(float64(todayCount), float64(yesterdayCount))
	revenueChange := s.calculatePctChange(todayRevenue, yesterdayRevenue)
	prepChange := todayAvgPrep - yesterdayAvgPrep
	activeChange := s.calculatePctChange(float64(activeUsersCount), float64(yesterdayActiveUsers))

	ordersChangeLabel := s.formatChange(countChange)
	if unpaidToday := todayAllOrders - todayCount; unpaidToday > 0 {
		ordersChangeLabel = fmt.Sprintf("%s (%d awaiting payment)", ordersChangeLabel, unpaidToday)
	}

	// Build stats card schema mapping
	stats := []model.StatsCard{
		{
			Title:  "Today's Orders",
			Value:  fmt.Sprintf("%d", todayCount),
			Change: ordersChangeLabel,
			Icon:   "orders",
		},
		{
			Title:  "Today's Revenue",
			Value:  fmt.Sprintf("₹%s", s.formatCurrency(todayRevenue)),
			Change: s.formatChange(revenueChange),
			Icon:   "revenue",
		},
		{
			Title:  "Avg Prep Time",
			Value:  fmt.Sprintf("%.0f min", todayAvgPrep),
			Change: s.formatPrepTimeChange(prepChange),
			Icon:   "prep_time",
		},
		{
			Title:  "Active Users",
			Value:  fmt.Sprintf("%d", activeUsersCount),
			Change: s.formatChange(activeChange),
			Icon:   "users",
		},
	}

	return &model.ManagerOverviewResponse{
		Stats:             stats,
		PendingOrders:     pending,
		LowInventoryAlert: alert,
	}, nil
}

// getActiveUsers queries Redis for active user session keys
func (s *DashboardService) getActiveUsers(ctx context.Context) int64 {
	if s.rdb == nil {
		return 0
	}
	keys, err := s.rdb.Keys(ctx, "user:email:*").Result()
	if err != nil {
		return 0
	}
	return int64(len(keys))
}

// getYesterdayActiveUsers queries historical records in Redis or defaults to active counts
func (s *DashboardService) getYesterdayActiveUsers(ctx context.Context) int64 {
	if s.rdb == nil {
		return 0
	}
	val, err := s.rdb.Get(ctx, "stats:active_users:yesterday").Int64()
	if err != nil {
		return 0
	}
	return val
}

func (s *DashboardService) calculatePctChange(current, previous float64) float64 {
	if previous == 0 {
		if current > 0 {
			return 100.0
		}
		return 0.0
	}
	return ((current - previous) / previous) * 100.0
}

func (s *DashboardService) formatChange(pct float64) string {
	if pct == 0 {
		return "0%"
	}
	sign := "+"
	if pct < 0 {
		sign = ""
	}
	return fmt.Sprintf("%s%.0f%%", sign, pct)
}

func (s *DashboardService) formatPrepTimeChange(diff float64) string {
	if diff == 0 {
		return "0 min"
	}
	sign := "+"
	if diff < 0 {
		sign = ""
	}
	return fmt.Sprintf("%s%.0f min", sign, diff)
}

func (s *DashboardService) formatCurrency(val float64) string {
	str := fmt.Sprintf("%.0f", val)
	if len(str) <= 3 {
		return str
	}
	lastThree := str[len(str)-3:]
	rest := str[:len(str)-3]
	if len(rest) == 0 {
		return lastThree
	}
	return fmt.Sprintf("%s,%s", rest, lastThree)
}

// calculateStatus determines stock alert thresholds based on quantity
func calculateStatus(current, min float64) string {
	if current <= 0 {
		return "Out of Stock"
	}
	if current <= min {
		return "Low Stock"
	}
	return "In Stock"
}

func (s *DashboardService) ListInventoryItems(ctx context.Context) ([]model.InventoryItem, error) {
	return s.repo.ListInventoryItems()
}

func (s *DashboardService) CreateInventoryItem(ctx context.Context, req model.InventoryItem) (*model.InventoryItem, error) {
	id := fmt.Sprintf("ING-%d", time.Now().UnixNano()/1000000) // unique mills timestamp ID
	status := calculateStatus(req.CurrentStock, req.MinStock)
	
	item := model.InventoryItem{
		ID:            id,
		Name:          req.Name,
		Category:      req.Category,
		CurrentStock:  req.CurrentStock,
		MinStock:      req.MinStock,
		MaxStock:      req.MaxStock,
		Unit:          req.Unit,
		Status:        status,
		LastRestocked: time.Now(),
		Notes:         req.Notes,
	}

	if err := s.repo.CreateInventoryItem(&item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *DashboardService) UpdateInventoryItem(ctx context.Context, id string, req model.InventoryItem) (*model.InventoryItem, error) {
	status := calculateStatus(req.CurrentStock, req.MinStock)
	updates := map[string]interface{}{
		"name":          req.Name,
		"category":      req.Category,
		"current_stock": req.CurrentStock,
		"min_stock":     req.MinStock,
		"max_stock":     req.MaxStock,
		"unit":          req.Unit,
		"status":        status,
		"notes":         req.Notes,
	}

	if err := s.repo.UpdateInventoryItem(id, updates); err != nil {
		return nil, err
	}
	return s.repo.FindInventoryByID(id)
}

func (s *DashboardService) RestockInventoryItem(ctx context.Context, id string, amount float64, notes string) (*model.InventoryItem, error) {
	item, err := s.repo.FindInventoryByID(id)
	if err != nil {
		return nil, err
	}

	newStock := item.CurrentStock + amount
	if newStock > item.MaxStock {
		newStock = item.MaxStock // Caps quantity to max stock limit
	}
	status := calculateStatus(newStock, item.MinStock)

	updates := map[string]interface{}{
		"current_stock":  newStock,
		"status":         status,
		"last_restocked": time.Now(),
		"notes":          notes,
	}

	if err := s.repo.UpdateInventoryItem(id, updates); err != nil {
		return nil, err
	}
	return s.repo.FindInventoryByID(id)
}

func (s *DashboardService) DeleteInventoryItem(ctx context.Context, id string) error {
	return s.repo.DeleteInventoryItem(id)
}
