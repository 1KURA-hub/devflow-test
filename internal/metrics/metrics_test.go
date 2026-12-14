package metrics

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
)

type stubSQLDriver struct{}

func (stubSQLDriver) Open(string) (driver.Conn, error) {
	return stubSQLConn{}, nil
}

type stubSQLConn struct{}

func (stubSQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (stubSQLConn) Close() error                        { return nil }
func (stubSQLConn) Begin() (driver.Tx, error)           { return nil, nil }
func (stubSQLConn) Ping(context.Context) error          { return nil }

func init() {
	sql.Register("devflow_metrics_stub", stubSQLDriver{})
}

func TestScrapeExposesAllRequiredMetrics(t *testing.T) {
	m := New()

	sqlDB, err := sql.Open("devflow_metrics_stub", "")
	if err != nil {
		t.Fatalf("open stub sql.DB: %v", err)
	}
	defer sqlDB.Close()

	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping stub sql.DB: %v", err)
	}
	if err := m.RegisterDBStats(sqlDB, "devflow"); err != nil {
		t.Fatalf("RegisterDBStats() first call error = %v", err)
	}
	if err := m.RegisterDBStats(sqlDB, "devflow"); err != nil {
		t.Fatalf("RegisterDBStats() duplicate call error = %v", err)
	}

	m.ObserveHTTPRequest("GET", "/api/posts/:id", http.StatusOK, 42*time.Millisecond)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}

	body := rec.Body.String()
	requiredMetrics := []string{
		"devflow_http_requests_total",
		"devflow_http_request_duration_seconds",
		"devflow_cache_ops_total",
		"devflow_mq_publish_total",
		"devflow_mq_consume_total",
		`go_sql_open_connections{db_name="devflow"}`,
		`go_sql_wait_count_total{db_name="devflow"}`,
		`go_sql_wait_duration_seconds_total{db_name="devflow"}`,
		"go_goroutines",
	}
	for _, metricName := range requiredMetrics {
		if !strings.Contains(body, metricName) {
			t.Fatalf("metrics output missing %q\n%s", metricName, body)
		}
	}
}

func TestHTTPDurationBucketsMatchSpec(t *testing.T) {
	m := New()
	m.ObserveHTTPRequest(http.MethodGet, "/api/feed/hot", http.StatusOK, 150*time.Millisecond)

	families, err := m.Registry().Gather()
	if err != nil {
		t.Fatalf("Gather() error = %v", err)
	}

	var durationFamily *dto.MetricFamily
	for _, family := range families {
		if family.GetName() == "devflow_http_request_duration_seconds" {
			durationFamily = family
			break
		}
	}
	if durationFamily == nil || len(durationFamily.GetMetric()) != 1 {
		t.Fatalf("devflow_http_request_duration_seconds family missing or unexpected metric count")
	}

	buckets := durationFamily.GetMetric()[0].GetHistogram().GetBucket()
	gotBounds := make([]float64, 0, len(buckets))
	for _, bucket := range buckets {
		gotBounds = append(gotBounds, bucket.GetUpperBound())
	}
	if !slices.Equal(gotBounds, HTTPDurationBuckets) {
		t.Fatalf("histogram buckets = %v, want %v", gotBounds, HTTPDurationBuckets)
	}
}

func TestConcurrentMetricRecording(t *testing.T) {
	m := New()
	const workers = 8
	const iterations = 25

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				m.ObserveHTTPRequest(http.MethodGet, "/api/posts/:id", http.StatusOK, time.Millisecond)
				m.RecordCacheOp(CacheOpGet, CacheResultHit)
				m.RecordMQPublish(queueFeedDistribute, MQResultOK)
				m.RecordMQConsume(queueNotificationCreate, MQResultDuplicate)
			}
		}()
	}
	wg.Wait()

	want := float64(workers * iterations)
	if got := m.CacheOpCount(CacheOpGet, CacheResultHit); got != want {
		t.Fatalf("CacheOpCount = %v, want %v", got, want)
	}
	if got := m.MQPublishCount(queueFeedDistribute, MQResultOK); got != want {
		t.Fatalf("MQPublishCount = %v, want %v", got, want)
	}
	if got := m.MQConsumeCount(queueNotificationCreate, MQResultDuplicate); got != want {
		t.Fatalf("MQConsumeCount = %v, want %v", got, want)
	}
}
