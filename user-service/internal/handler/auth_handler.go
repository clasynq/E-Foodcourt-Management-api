package handler

import (
	"net/http"
	"strings"

	"user-service/internal/model"
	"user-service/internal/service"

	"github.com/gin-gonic/gin"
)

// AuthHandler holds the controllers for user registration and login requests.
type AuthHandler struct {
	svc service.AuthService
}

// NewAuthHandler creates a new instance of AuthHandler.
func NewAuthHandler(svc service.AuthService) *AuthHandler {
	return &AuthHandler{svc: svc}
}

// Signup processes registrations.
func (h *AuthHandler) Signup(c *gin.Context) {
	var req model.SignupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	user, err := h.svc.Register(req)
	if err != nil {
		// Capture GORM / PostgreSQL index unique constraint violations (e.g. email/username duplicate)
		errMsg := err.Error()
		if strings.Contains(errMsg, "duplicate key value violates unique constraint") {
			if strings.Contains(errMsg, "email") {
				c.JSON(http.StatusConflict, gin.H{"error": "Email is already registered"})
				return
			}
			if strings.Contains(errMsg, "username") {
				c.JSON(http.StatusConflict, gin.H{"error": "Username is already taken"})
				return
			}
			if strings.Contains(errMsg, "phone") {
				c.JSON(http.StatusConflict, gin.H{"error": "Phone number is already in use"})
				return
			}
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to register user: " + err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"message": "User registered successfully",
		"user":    user,
	})
}

// Login validates user credentials and returns a JWT access token.
func (h *AuthHandler) Login(c *gin.Context) {
	var req model.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	token, user, err := h.svc.Authenticate(req)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Login successful",
		"token":   token,
		"user": gin.H{
			"id":       user.ID,
			"name":     user.Name,
			"username": user.Username,
			"email":    user.Email,
			"role":     user.Role,
		},
	})
}

// Logout invalidates the client's current jwt token
func (h *AuthHandler) Logout(c *gin.Context) {
	authHeader := c.GetHeader("Authorization")
	if authHeader == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Authorization header is required"})
		return
	}

	// split token from the header
	parts := strings.Split(authHeader, " ")
	if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid Authorization header format."})
		return
	}
	tokenString := parts[1]

	// Add token to blacklist in Redis
	err := h.svc.BlacklistToken(tokenString)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to log out: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Logout successful"})
}

// SendOTP triggres OTP generation
func (h *AuthHandler) SendOTP(c *gin.Context) {
	var req model.SendOTPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.svc.SendOTP(req.Email); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to send OTP: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "OTP verification code sent successfully to " + req.Email,
	})
}

// VerifyOTP validates the otp which is submitted by the user
func (h *AuthHandler) VerifyOTP(c *gin.Context) {
	var req model.VerifyOTPRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	valid, err := h.svc.VerifyOTP(req.Email, req.OTP)
	if err != nil || !valid {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "OTP verified successfully",
	})
}

// ForgotPassword sends the OTP to the user's email
func (h *AuthHandler) ForgotPassword(c *gin.Context) {
	var req model.ForgotPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.svc.ForgotPassword(req.Email); err != nil {
		//Don't reveal if email exist, or reveal only internally
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "if this email is registered, a password reset code has been sent."})
}

func (h *AuthHandler) ResetPassword(c *gin.Context) {
	var req model.ResetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := h.svc.ResetPassword(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Password reset successfully"})
}

// ListRegisteredStudents returns registered CUSTOMER profiles for internal service-to-service sync.
func (h *AuthHandler) ListRegisteredStudents(c *gin.Context) {
	users, err := h.svc.ListRegisteredStudents()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch registered students"})
		return
	}
	c.JSON(http.StatusOK, users)
}

// LookupUserByEmail returns a single user by email for internal service-to-service verification.
func (h *AuthHandler) LookupUserByEmail(c *gin.Context) {
	email := c.Query("email")
	if email == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "email query parameter is required"})
		return
	}
	user, err := h.svc.FindUserByEmail(email)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	c.JSON(http.StatusOK, user)
}

// SyncCardUID updates card_uid on a user record after manager verification in wallet-service.
func (h *AuthHandler) SyncCardUID(c *gin.Context) {
	var req struct {
		Email   string `json:"email" binding:"required,email"`
		CardUID string `json:"cardUid" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := h.svc.SyncCardUID(req.Email, req.CardUID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to sync card UID"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Card UID synced"})
}
