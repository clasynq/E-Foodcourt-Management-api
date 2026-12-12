package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"manager-dashboard/internal/model"
)

type fakeDashboardStore struct {
	lowStock []model.InventoryItem
}

func (f *fakeDashboardStore) GetLowStockItems() ([]model.InventoryItem, error) {
	return f.lowStock, nil
}
func (f *fakeDashboardStore) GetPendingAndPreparingOrders() ([]model.LocalOrder, error) {
	return nil, nil
}
func (f *fakeDashboardStore) GetTodayStats() (int64, float64, float64, error)     { return 0, 0, 0, nil }
func (f *fakeDashboardStore) GetYesterdayStats() (int64, float64, float64, error) { return 0, 0, 0, nil }
func (f *fakeDashboardStore) ListInventoryItems() ([]model.InventoryItem, error)  { return nil, nil }
func (f *fakeDashboardStore) FindInventoryByID(id string) (*model.InventoryItem, error) {
	return nil, nil
}
func (f *fakeDashboardStore) CreateInventoryItem(item *model.InventoryItem) error { return nil }
func (f *fakeDashboardStore) UpdateInventoryItem(id string, updates map[string]interface{}) error {
	return nil
}
func (f *fakeDashboardStore) DeleteInventoryItem(id string) error { return nil }

func TestGetOverviewUsesRealOrderAndUserServices(t *testing.T) {
	orderSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(model.ExternalOrdersOverviewDTO{
			TodayOrders:      3,
			TodayAllOrders:   4,
			TodayRevenue:     1420,
			TodayAvgPrep:     11,
			YesterdayOrders:  2,
			YesterdayRevenue: 1000,
			PendingOrders: []model.LocalOrder{
				{
					ID:            "DS-REAL01",
					CustomerName:  "Surajit Sutradhar",
					ItemsCount:    2,
					ItemsSummary:  "Masala Dosa x2",
					TotalAmount:   168,
					Status:        "CONFIRMED",
					PaymentStatus: "PAID",
					Priority:      "normal",
					PrepTime:      12,
					CreatedAt:     time.Now(),
				},
			},
			LowStockFoodNames: []string{"Paneer Wrap"},
		})
	}))
	defer orderSrv.Close()

	userSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"u1"},{"id":"u2"},{"id":"u3"}]`))
	}))
	defer userSrv.Close()

	store := &fakeDashboardStore{
		lowStock: []model.InventoryItem{{Name: "Basmati Rice"}},
	}
	svc := NewDashboardService(store, nil, WithOrderServiceURL(orderSrv.URL), WithUserServiceURL(userSrv.URL))

	overview, err := svc.GetOverview(context.Background())
	if err != nil {
		t.Fatalf("unexpected overview error: %v", err)
	}
	if overview.Stats[0].Value != "3" || overview.Stats[1].Value != "₹1,420" || overview.Stats[2].Value != "11 min" || overview.Stats[3].Value != "3" {
		t.Fatalf("unexpected stats: %+v", overview.Stats)
	}
	if len(overview.PendingOrders) != 1 || overview.PendingOrders[0].ID != "DS-REAL01" {
		t.Fatalf("expected DS-REAL01 in pending orders, got %+v", overview.PendingOrders)
	}
	if overview.LowInventoryAlert == nil || len(overview.LowInventoryAlert.Items) != 2 {
		t.Fatalf("expected merged low stock alert items, got %+v", overview.LowInventoryAlert)
	}
}

