package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestRequestTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("sets deadline when duration > 0", func(t *testing.T) {
		router := gin.New()
		router.Use(RequestTimeout(500 * time.Millisecond))

		var hasDeadline bool
		var remaining time.Duration
		router.GET("/ping", func(c *gin.Context) {
			deadline, ok := c.Request.Context().Deadline()
			hasDeadline = ok
			remaining = time.Until(deadline)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if !hasDeadline {
			t.Fatal("expected request context to have deadline")
		}
		if remaining <= 0 || remaining > 600*time.Millisecond {
			t.Fatalf("unexpected deadline remaining %v", remaining)
		}
	})

	t.Run("noop when duration <= 0", func(t *testing.T) {
		router := gin.New()
		router.Use(RequestTimeout(0))

		var hasDeadline bool
		router.GET("/ping", func(c *gin.Context) {
			_, hasDeadline = c.Request.Context().Deadline()
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if hasDeadline {
			t.Fatal("expected no deadline when duration <= 0")
		}
	})
}
