package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"api-gateway/internal/config"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

// Claims represents the JWT structure signed by user-service
type Claims struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
	Email  string `json:"email,omitempty"`
	Name   string `json:"name,omitempty"`
	jwt.RegisteredClaims
}

// CachedUser represents the JSON schema cached in Redis under user:id:<userID>
type CachedUser struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Username  string    `json:"username"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// CORSMiddleware provides cross-origin headers configuration
func CORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			c.Writer.Header().Set("Access-Control-Allow-Origin", origin)
		} else {
			c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		}
		c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, accept, origin, Cache-Control, X-Requested-With, X-User-Id, X-User-Role")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS, GET, PUT, DELETE, PATCH")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// AuthMiddleware intercepts requests to parse JWT, check Redis blacklist, and inject header information.
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path

		// Always strip client-supplied identity headers so they can never be spoofed downstream.
		c.Request.Header.Del("X-User-Id")
		c.Request.Header.Del("X-User-Role")
		c.Request.Header.Del("X-User-Name")
		c.Request.Header.Del("X-User-Email")

		// Menu photographs are public assets loaded by ordinary image elements.
		if (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) &&
			strings.HasPrefix(path, "/api/manager/uploads/") {
			c.Next()
			return
		}

		// Bypass auth for public auth endpoints and options requests
		if c.Request.Method == "OPTIONS" ||
			path == "/api/auth/login" ||
			path == "/api/auth/signup" ||
			path == "/api/auth/send-otp" ||
			path == "/api/auth/verify-otp" ||
			path == "/api/auth/forgot-password" ||
			path == "/api/auth/reset-password" ||
			path == "/api/wallet/webhook/razorpay" ||
			path == "/api/staff/login" ||
			path == "/api/staff/login/initiate" ||
			path == "/api/staff/login/verify" ||
			strings.HasPrefix(path, "/api/rfid") {
			c.Next()
			return
		}

		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header is required"})
			c.Abort()
			return
		}

		parts := strings.Split(authHeader, " ")
		if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header must be Bearer token"})
			c.Abort()
			return
		}

		tokenString := parts[1]

		// 1. Check if token is blacklisted in Redis
		ctx := c.Request.Context()
		isBlacklisted, err := config.RDB.Exists(ctx, "blacklist:"+tokenString).Result()
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Authentication verification unavailable"})
			c.Abort()
			return
		}
		if isBlacklisted > 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Token has been invalidated (logged out)"})
			c.Abort()
			return
		}

		// 2. Parse token using SECRECT_KEY
		secretKey := os.Getenv("SECRECT_KEY")
		if secretKey == "" {
			// Fallback to JWT_SECRET if SECRECT_KEY is not set
			secretKey = os.Getenv("JWT_SECRET")
		}
		if secretKey == "" {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Server JWT signing key is not configured"})
			c.Abort()
			return
		}

		claims := &Claims{}
		token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
			}
			return []byte(secretKey), nil
		})

		if err != nil || !token.Valid {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid or expired token", "details": err.Error()})
			c.Abort()
			return
		}

		// 3. Inject standard identity headers (with claims fallback if Redis cache misses)
		c.Request.Header.Set("X-User-Id", claims.UserID)
		c.Request.Header.Set("X-User-Role", claims.Role)
		if claims.Name != "" {
			c.Request.Header.Set("X-User-Name", claims.Name)
		}
		if claims.Email != "" {
			c.Request.Header.Set("X-User-Email", strings.ToLower(strings.TrimSpace(claims.Email)))
		}

		// 4. Try retrieving name/email from Redis cache to enrich headers
		userCacheKey := "user:id:" + claims.UserID
		cachedUserData, err := config.RDB.Get(ctx, userCacheKey).Result()
		if err == nil && cachedUserData != "" {
			var user CachedUser
			if err := json.Unmarshal([]byte(cachedUserData), &user); err == nil {
				if user.Name != "" {
					c.Request.Header.Set("X-User-Name", user.Name)
				}
				if user.Email != "" {
					c.Request.Header.Set("X-User-Email", strings.ToLower(strings.TrimSpace(user.Email)))
				}
			}
		}

		c.Next()
	}
}
