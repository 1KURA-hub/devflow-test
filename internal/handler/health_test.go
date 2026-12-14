package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"devflow/internal/config"
	"devflow/internal/metrics"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

type healthEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Status string                           `json:"status"`
		App    string                           `json:"app"`
		Env    string                           `json:"env"`
		Checks map[string]dependencyCheckStatus `json:"checks"`
	} `json:"data"`
}

func TestHealthzAlwaysReturns200WithoutCheckingDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var called atomic.Int32
	app := NewApp(Dependencies{
		Config:  config.Config{AppEnv: "test"},
		Metrics: metrics.New(),
		ReadinessChecks: []ReadinessCheck{
			{
				Name: "mysql",
				Check: func(context.Context) error {
					called.Add(1)
					return errors.New("mysql down")
				},
			},
		},
	})
	router := NewRouter(app)

	for _, path := range []string{"/healthz", "/api/healthz"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		var body healthEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s body: %v", path, err)
		}
		if body.Data.Status != "ok" || body.Data.App != "devflow" || body.Data.Env != "test" {
			t.Fatalf("GET %s unexpected data: %+v", path, body.Data)
		}
	}

	if called.Load() != 0 {
		t.Fatalf("/healthz invoked readiness check %d times, want 0", called.Load())
	}
}

func TestReadyzAllHealthyAndSkippedOptionalDeps(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("all dependencies pass", func(t *testing.T) {
		app := NewApp(Dependencies{
			Config:  config.Config{AppEnv: "test"},
			Metrics: metrics.New(),
			ReadinessChecks: []ReadinessCheck{
				{Name: "mysql", Check: func(context.Context) error { return nil }},
				{Name: "redis", Check: func(context.Context) error { return nil }},
				{Name: "rabbitmq", Check: func(context.Context) error { return nil }},
			},
		})
		rec := httptest.NewRecorder()
		NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /readyz status = %d, want 200", rec.Code)
		}
		var body healthEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /readyz body: %v", err)
		}
		if body.Data.Status != "ready" {
			t.Fatalf("readyz status = %q, want ready", body.Data.Status)
		}
		for _, dep := range []string{"mysql", "redis", "rabbitmq"} {
			if body.Data.Checks[dep].Status != "ok" {
				t.Fatalf("check %s status = %q, want ok", dep, body.Data.Checks[dep].Status)
			}
		}
	})

	t.Run("nil redis and rabbitmq are skipped", func(t *testing.T) {
		app := NewApp(Dependencies{
			Config:  config.Config{AppEnv: "test"},
			Metrics: metrics.New(),
			ReadinessChecks: []ReadinessCheck{
				{Name: "mysql", Check: func(context.Context) error { return nil }},
				{Name: "redis", Skipped: true},
				{Name: "rabbitmq", Skipped: true},
			},
		})
		rec := httptest.NewRecorder()
		NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /readyz status = %d, want 200", rec.Code)
		}
		var body healthEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /readyz body: %v", err)
		}
		if body.Data.Checks["redis"].Status != "skipped" || body.Data.Checks["rabbitmq"].Status != "skipped" {
			t.Fatalf("expected skipped statuses, got %+v", body.Data.Checks)
		}
	})
}

func TestReadyzReportsFailedDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("redis failure returns 503 naming redis", func(t *testing.T) {
		app := NewApp(Dependencies{
			Config:  config.Config{AppEnv: "test"},
			Metrics: metrics.New(),
			ReadinessChecks: []ReadinessCheck{
				{Name: "mysql", Check: func(context.Context) error { return nil }},
				{Name: "redis", Check: func(context.Context) error { return errors.New("connection refused") }},
				{Name: "rabbitmq", Check: func(context.Context) error { return nil }},
			},
		})
		rec := httptest.NewRecorder()
		NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /readyz status = %d, want 503", rec.Code)
		}
		raw := rec.Body.String()
		if !strings.Contains(raw, "redis") {
			t.Fatalf("readyz body %q does not identify redis", raw)
		}
		var body healthEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /readyz body: %v", err)
		}
		if body.Code != http.StatusServiceUnavailable || !strings.Contains(body.Message, "redis") {
			t.Fatalf("unexpected envelope: %+v", body)
		}
		if body.Data.Checks["redis"].Status != "error" || body.Data.Checks["mysql"].Status != "ok" {
			t.Fatalf("unexpected checks: %+v", body.Data.Checks)
		}
	})

	t.Run("multiple failures list all failed dependencies", func(t *testing.T) {
		app := NewApp(Dependencies{
			Config:  config.Config{AppEnv: "test"},
			Metrics: metrics.New(),
			ReadinessChecks: []ReadinessCheck{
				{Name: "mysql", Check: func(context.Context) error { return errors.New("dial timeout") }},
				{Name: "redis", Check: func(context.Context) error { return nil }},
				{Name: "rabbitmq", Check: func(context.Context) error { return errors.New("channel closed") }},
			},
		})
		rec := httptest.NewRecorder()
		NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /readyz status = %d, want 503", rec.Code)
		}
		var body healthEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /readyz body: %v", err)
		}
		if !strings.Contains(body.Message, "mysql") || !strings.Contains(body.Message, "rabbitmq") {
			t.Fatalf("message %q should list mysql and rabbitmq", body.Message)
		}
	})
}

func TestReadyzRunsChecksConcurrentlyWithPerCheckTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const checkTimeout = 100 * time.Millisecond

	hangingCheck := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}

	app := NewApp(Dependencies{
		Config:           config.Config{AppEnv: "test"},
		Metrics:          metrics.New(),
		ReadinessTimeout: checkTimeout,
		ReadinessChecks: []ReadinessCheck{
			{Name: "mysql", Check: hangingCheck},
			{Name: "redis", Check: hangingCheck},
			{Name: "rabbitmq", Check: hangingCheck},
		},
	})

	start := time.Now()
	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	elapsed := time.Since(start)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz status = %d, want 503", rec.Code)
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("readyz took %v, expected concurrent 100ms timeout (< 250ms)", elapsed)
	}

	var body healthEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /readyz body: %v", err)
	}
	for _, dep := range []string{"mysql", "redis", "rabbitmq"} {
		if !strings.Contains(body.Data.Checks[dep].Error, context.DeadlineExceeded.Error()) {
			t.Fatalf("check %s error = %q, want deadline exceeded", dep, body.Data.Checks[dep].Error)
		}
	}
}

func TestRoutersExposeMetricsAndDeduplicateRouteLabels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := metrics.New()
	app := NewApp(Dependencies{
		Config:  config.Config{AppEnv: "test"},
		Metrics: m,
		ReadinessChecks: []ReadinessCheck{
			{Name: "mysql", Check: func(context.Context) error { return nil }},
		},
	})

	router := NewRouter(app)
	for _, path := range []string{"/api/posts/bad-1", "/api/posts/bad-2"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status = %d, want 400", path, rec.Code)
		}
	}

	workerRouter := NewWorkerRouter(app)
	for _, tc := range []struct {
		name   string
		engine *gin.Engine
	}{
		{name: "server", engine: router},
		{name: "worker", engine: workerRouter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			for _, name := range []string{
				`devflow_http_requests_total{method="GET",route="/api/posts/:id",status="400"} 2`,
				`devflow_http_request_duration_seconds_count{method="GET",route="/api/posts/:id"} 2`,
				"devflow_cache_ops_total",
				"devflow_mq_publish_total",
				"devflow_mq_consume_total",
				"go_goroutines",
			} {
				if !strings.Contains(body, name) {
					t.Fatalf("%s /metrics missing %q", tc.name, name)
				}
			}
			if strings.Contains(body, "/api/posts/bad-1") || strings.Contains(body, "/api/posts/bad-2") {
				t.Fatalf("%s /metrics leaked raw path instead of route template", tc.name)
			}

			readyRec := httptest.NewRecorder()
			tc.engine.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if readyRec.Code != http.StatusOK {
				t.Fatalf("%s GET /readyz status = %d, want 200", tc.name, readyRec.Code)
			}
		})
	}
}

func TestDefaultReadinessChecksWithFailingRedis(t *testing.T) {
	gin.SetMode(gin.TestMode)
	failingRedis := redis.NewClient(&redis.Options{
		Addr: "127.0.0.1:0",
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("redis dial refused")
		},
		MaxRetries: 0,
	})
	defer failingRedis.Close()

	app := NewApp(Dependencies{
		Config:      config.Config{AppEnv: "test"},
		Metrics:     metrics.New(),
		RedisClient: failingRedis,
	})

	rec := httptest.NewRecorder()
	NewRouter(app).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /readyz status = %d, want 503", rec.Code)
	}
	var body healthEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /readyz body: %v", err)
	}
	if body.Data.Checks["mysql"].Status != "error" || body.Data.Checks["redis"].Status != "error" {
		t.Fatalf("expected mysql and redis errors, got %+v", body.Data.Checks)
	}
	if body.Data.Checks["rabbitmq"].Status != "skipped" {
		t.Fatalf("expected rabbitmq skipped, got %+v", body.Data.Checks["rabbitmq"])
	}
}
