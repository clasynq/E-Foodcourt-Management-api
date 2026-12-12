package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCashAuthorization(t *testing.T) {
	t.Setenv("SECRECT_KEY", "test-secret")
	router := gin.New()
	router.POST("/cash", RequireCashStaff, func(c *gin.Context) { c.Status(204) })
	for _, tc := range []struct {
		role, key string
		want      int
	}{{"MANAGER", "test-secret", 204}, {"ADMIN", "test-secret", 204}, {"STUDENT", "test-secret", 403}, {"CHEF", "test-secret", 403}, {"MANAGER", "wrong", 401}, {"", "", 401}} {
		req := httptest.NewRequest("POST", "/cash", nil)
		req.Header.Set("X-User-Role", "MANAGER")
		if tc.key != "" {
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": "1", "role": tc.role, "exp": time.Now().Add(time.Hour).Unix()}).SignedString([]byte(tc.key))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("role %q: got %d want %d", tc.role, w.Code, tc.want)
		}
	}
}
