package handler

import (
	"errors"
	"net/http"
	"order-kitchen-service/internal/model"
	"order-kitchen-service/internal/repository"
	"order-kitchen-service/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// OrderHandler serves as the HTTP entry points for handling Order & Kitchen API endpoints
type OrderHandler struct {
	srv *service.OrderService
}

// NewOrderHandler initializes and returns a pointer to an OrderHandler
func NewOrderHandler(srv *service.OrderService) *OrderHandler {
	return &OrderHandler{srv: srv}
}

// GetActiveOrders processes GET /api/manager/orders and GET /api/chef/orders
// It responds with paid orders for the kitchen & manager dashboards (excluding unpaid PENDING orders).
func (h *OrderHandler) GetActiveOrders(c *gin.Context) {
	ctx := c.Request.Context()
	orders, err := h.srv.GetActiveOrders(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to load active orders",
			"details": err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, orders)
}

// UpdateOrderStatus processes PUT /api/manager/orders/:id/status and PUT /api/chef/orders/:id/status
func (h *OrderHandler) UpdateOrderStatus(c *gin.Context) {
	id := c.Param("id")

	var req struct {
		Status string `json:"status" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request payload. 'status' is required"})
		return
	}

	ctx := c.Request.Context()
	err := h.srv.UpdateOrderStatus(ctx, id, req.Status)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.Is(err, repository.ErrOrderUnpaid):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrInvalidOrderInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":   "Failed to update order status",
				"details": err.Error(),
			})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Order status updated successfully",
		"id":      id,
		"status":  service.NormalizeStatus(req.Status),
	})
}

// CreateOrder processes POST /api/student/orders
func (h *OrderHandler) CreateOrder(c *gin.Context) {
	userID := c.GetHeader("X-User-Id")
	userEmail := c.GetHeader("X-User-Email")
	userName := c.GetHeader("X-User-Name")
	if userID == "" || userEmail == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated student identity is required"})
		return
	}

	var req model.CreateOrderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx := c.Request.Context()
	order, existing, err := h.srv.CreateOrder(ctx, userID, userEmail, userName, req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidOrderInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrFoodNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrFoodUnavailable), errors.Is(err, service.ErrInsufficientStock):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create order", "details": err.Error()})
		}
		return
	}

	if existing {
		c.JSON(http.StatusOK, order)
		return
	}
	c.JSON(http.StatusCreated, order)
}

// GetStudentOrders processes GET /api/student/orders
func (h *OrderHandler) GetStudentOrders(c *gin.Context) {
	userID := c.GetHeader("X-User-Id")
	userEmail := c.GetHeader("X-User-Email")
	if userID == "" && userEmail == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated student identity is required"})
		return
	}

	ctx := c.Request.Context()
	orders, err := h.srv.GetOrdersByStudent(ctx, userID, userEmail)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch student orders", "details": err.Error()})
		return
	}
	c.JSON(http.StatusOK, orders)
}

// GetPendingOrderForRFID processes GET /api/internal/orders/pending?email=...
func (h *OrderHandler) GetPendingOrderForRFID(c *gin.Context) {
	email := c.Query("email")
	if email == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "email query parameter is required"})
		return
	}

	ctx := c.Request.Context()
	order, err := h.srv.GetPendingUnpaidOrderByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "No pending unpaid order found for student"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to lookup pending order", "details": err.Error()})
		return
	}

	c.JSON(http.StatusOK, order)
}

// InitOrderPayment processes POST /api/student/orders/:id/init-payment
func (h *OrderHandler) InitOrderPayment(c *gin.Context) {
	userID := c.GetHeader("X-User-Id")
	userEmail := c.GetHeader("X-User-Email")
	if userID == "" && userEmail == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated student identity is required"})
		return
	}

	breakdown, err := h.srv.CalculateAndInitPayment(c.Request.Context(), userID, userEmail, c.Param("id"))
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		case errors.Is(err, service.ErrOrderForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrOrderNotPayable):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to calculate order payment", "details": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, breakdown)
}

// SelectCashPayment processes POST /api/student/orders/:id/pay-cash
func (h *OrderHandler) SelectCashPayment(c *gin.Context) {
	userID := c.GetHeader("X-User-Id")
	userEmail := c.GetHeader("X-User-Email")
	if userID == "" && userEmail == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated student identity is required"})
		return
	}

	order, err := h.srv.SelectCashPayment(c.Request.Context(), userID, userEmail, c.Param("id"))
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		case errors.Is(err, service.ErrOrderForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrOrderNotPayable), errors.Is(err, repository.ErrOrderAlreadyPaid), errors.Is(err, repository.ErrInvalidTransition):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to select cash payment", "details": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Pay cash at the counter to send your order to the kitchen.",
		"order":   order,
	})
}

// PayOrderOnline processes POST /api/student/orders/:id/pay-online
func (h *OrderHandler) PayOrderOnline(c *gin.Context) {
	userID := c.GetHeader("X-User-Id")
	userEmail := c.GetHeader("X-User-Email")
	if userID == "" && userEmail == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Authenticated student identity is required"})
		return
	}

	var req model.PayOrderOnlineRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	order, alreadyPaid, err := h.srv.PayOrderOnline(c.Request.Context(), userID, userEmail, c.Param("id"), req.PaymentID)
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		case errors.Is(err, service.ErrOrderForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
		case errors.Is(err, repository.ErrOrderAlreadyPaid), errors.Is(err, repository.ErrInvalidTransition):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrVerificationUnavailable):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrPaymentMismatch), errors.Is(err, service.ErrInvalidOrderInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to record Razorpay payment", "details": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":     true,
		"alreadyPaid": alreadyPaid,
		"message":     "Online payment recorded! Order sent to kitchen.",
		"order":       order,
	})
}

// GetCashPendingOrders processes GET /api/manager/orders/cash-pending
func (h *OrderHandler) GetCashPendingOrders(c *gin.Context) {
	orders, err := h.srv.GetCashPendingOrders(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load cash-pending orders", "details": err.Error()})
		return
	}
	c.JSON(http.StatusOK, orders)
}

// ConfirmCashPayment processes POST /api/manager/orders/:id/confirm-cash
func (h *OrderHandler) ConfirmCashPayment(c *gin.Context) {
	order, alreadyPaid, err := h.srv.ConfirmCashOrder(c.Request.Context(), c.Param("id"))
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.Is(err, repository.ErrOrderAlreadyPaid), errors.Is(err, repository.ErrInvalidTransition):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrInvalidOrderInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to confirm cash payment", "details": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":     true,
		"alreadyPaid": alreadyPaid,
		"message":     "Cash received and order sent to kitchen!",
		"order":       order,
	})
}

// GetManagerOrdersOverview processes GET /api/internal/orders/overview for manager-dashboard.
func (h *OrderHandler) GetManagerOrdersOverview(c *gin.Context) {
	overview, err := h.srv.GetManagerOverview(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to compute manager overview", "details": err.Error()})
		return
	}
	c.JSON(http.StatusOK, overview)
}

// GetOrderForInternalRFID processes GET /api/internal/orders/:id?email=...
func (h *OrderHandler) GetOrderForInternalRFID(c *gin.Context) {
	order, err := h.srv.GetInternalOrderForPayment(c.Request.Context(), c.Param("id"), c.Query("email"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Armed unpaid order not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to lookup armed order", "details": err.Error()})
		return
	}
	c.JSON(http.StatusOK, order)
}

// MarkOrderPaid processes POST /api/internal/orders/:id/mark-paid
func (h *OrderHandler) MarkOrderPaid(c *gin.Context) {
	id := c.Param("id")
	var req model.MarkOrderPaidRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx := c.Request.Context()
	order, alreadyPaid, err := h.srv.MarkOrderPaid(ctx, id, req.PaymentRef, req.PaymentMethod)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrOrderNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		case errors.Is(err, repository.ErrOrderAlreadyPaid):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		case errors.Is(err, service.ErrInvalidOrderInput):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to mark order paid", "details": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"order":       order,
		"alreadyPaid": alreadyPaid,
	})
}
