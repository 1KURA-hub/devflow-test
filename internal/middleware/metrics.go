package middleware

import (
	"time"

	"devflow/internal/metrics"

	"github.com/gin-gonic/gin"
)

const unmatchedRoute = "unmatched"

var skippedMetricPaths = map[string]struct{}{
	"/metrics":     {},
	"/healthz":     {},
	"/api/healthz": {},
	"/readyz":      {},
}

// Metrics records request count and latency using the Gin route template as the route label.
func Metrics(m *metrics.Metrics) gin.HandlerFunc {
	if m == nil {
		m = metrics.Default()
	}
	return func(c *gin.Context) {
		if _, skip := skippedMetricPaths[c.Request.URL.Path]; skip {
			c.Next()
			return
		}

		start := time.Now()
		c.Next()

		route := c.FullPath()
		if _, skip := skippedMetricPaths[route]; skip {
			return
		}
		if route == "" {
			route = unmatchedRoute
		}

		m.ObserveHTTPRequest(c.Request.Method, route, c.Writer.Status(), time.Since(start))
	}
}
