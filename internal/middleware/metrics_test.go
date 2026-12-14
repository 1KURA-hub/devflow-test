package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"devflow/internal/metrics"

	"github.com/gin-gonic/gin"
	dto "github.com/prometheus/client_model/go"
)

func TestMetricsMiddlewareUsesRouteTemplateAndSkipsProbes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := metrics.New()

	router := gin.New()
	router.Use(Metrics(m))
	router.GET("/api/posts/:id", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	router.GET("/healthz", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	router.GET("/api/healthz", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	router.GET("/readyz", func(c *gin.Context) {
		c.Status(http.StatusServiceUnavailable)
	})
	router.GET("/metrics", gin.WrapH(m.Handler()))

	for _, path := range []string{"/api/posts/1", "/api/posts/2"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
	}

	unmatchedReq := httptest.NewRequest(http.MethodGet, "/api/does-not-exist", nil)
	unmatchedRec := httptest.NewRecorder()
	router.ServeHTTP(unmatchedRec, unmatchedReq)
	if unmatchedRec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/does-not-exist status = %d, want 404", unmatchedRec.Code)
	}

	for _, skipped := range []string{"/metrics", "/healthz", "/api/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, skipped, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
	}

	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("Gather() error = %v", err)
	}

	reqFamily := findMetricFamily(t, families, "devflow_http_requests_total")
	durFamily := findMetricFamily(t, families, "devflow_http_request_duration_seconds")

	if len(reqFamily.GetMetric()) != 2 {
		t.Fatalf("devflow_http_requests_total series count = %d, want 2 (/api/posts/:id and unmatched)", len(reqFamily.GetMetric()))
	}
	if len(durFamily.GetMetric()) != 2 {
		t.Fatalf("devflow_http_request_duration_seconds series count = %d, want 2", len(durFamily.GetMetric()))
	}

	routesSeen := make(map[string]float64)
	for _, metric := range reqFamily.GetMetric() {
		labels := labelsToMap(metric.GetLabel())
		route := labels["route"]
		routesSeen[route] += metric.GetCounter().GetValue()
		if route == "/api/posts/:id" && labels["status"] != "200" {
			t.Fatalf("route /api/posts/:id status = %q, want 200", labels["status"])
		}
		if route == "unmatched" && labels["status"] != "404" {
			t.Fatalf("route unmatched status = %q, want 404", labels["status"])
		}
	}

	if routesSeen["/api/posts/:id"] != 2 {
		t.Fatalf("count for /api/posts/:id = %v, want 2", routesSeen["/api/posts/:id"])
	}
	if routesSeen["unmatched"] != 1 {
		t.Fatalf("count for unmatched = %v, want 1", routesSeen["unmatched"])
	}

	var durationSamples uint64
	for _, metric := range durFamily.GetMetric() {
		if labelsToMap(metric.GetLabel())["route"] == "/api/posts/:id" {
			durationSamples = metric.GetHistogram().GetSampleCount()
		}
	}
	if durationSamples != 2 {
		t.Fatalf("duration sample count for /api/posts/:id = %d, want 2", durationSamples)
	}
}

func findMetricFamily(t *testing.T, families []*dto.MetricFamily, name string) *dto.MetricFamily {
	t.Helper()
	for _, family := range families {
		if family.GetName() == name {
			return family
		}
	}
	t.Fatalf("metric family %q not found", name)
	return nil
}

func labelsToMap(pairs []*dto.LabelPair) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		out[pair.GetName()] = pair.GetValue()
	}
	return out
}
