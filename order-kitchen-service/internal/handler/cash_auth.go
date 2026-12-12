package handler

import (
	"crypto/subtle"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"net/http"
	"os"
	"strings"
)

func RequireCashStaff(c *gin.Context) {
	secret := os.Getenv("SECRECT_KEY")
	if secret == "" {
		secret = os.Getenv("JWT_SECRET")
	}
	if secret == "" {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "Staff authentication unavailable"})
		return
	}
	fields := strings.Fields(c.GetHeader("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	var claims struct {
		jwt.RegisteredClaims
		Role   string `json:"role"`
		UserID string `json:"user_id"`
	}
	_, err := jwt.ParseWithClaims(fields[1], &claims, func(*jwt.Token) (interface{}, error) { return []byte(secret), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil || claims.UserID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	if claims.Role != "MANAGER" && claims.Role != "ADMIN" {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	c.Next()
}

// RequireWalletService authenticates the RFID wallet's settlement callback.
func RequireWalletService(c *gin.Context) {
	secret := os.Getenv("WALLET_SETTLEMENT_TOKEN")
	if secret == "" {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-Wallet-Settlement-Token")), []byte(secret)) != 1 {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	c.Next()
}
