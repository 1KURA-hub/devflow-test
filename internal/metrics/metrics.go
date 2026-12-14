package metrics

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
)

const (
	CacheOpGet = "get"
	CacheOpSet = "set"
	CacheOpDel = "del"

	CacheResultHit   = "hit"
	CacheResultMiss  = "miss"
	CacheResultOK    = "ok"
	CacheResultError = "error"

	MQResultOK        = "ok"
	MQResultError     = "error"
	MQResultDuplicate = "duplicate"

	queueFeedDistribute     = "devflow.feed.distribute"
	queueNotificationCreate = "devflow.notification.create"
)

// HTTPDurationBuckets matches the ChaosLab design specification (4.1).
var HTTPDurationBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10}

// Metrics holds all Prometheus collectors and the dedicated registry for DevFlow.
type Metrics struct {
	registry            *prometheus.Registry
	httpRequestsTotal   *prometheus.CounterVec
	httpRequestDuration *prometheus.HistogramVec
	cacheOpsTotal       *prometheus.CounterVec
	mqPublishTotal      *prometheus.CounterVec
	mqConsumeTotal      *prometheus.CounterVec
}

var defaultMetrics = New()

// New creates an isolated Metrics registry with Go, process, HTTP, cache, and MQ collectors.
func New() *Metrics {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	httpRequestsTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "devflow_http_requests_total",
			Help: "Total number of HTTP requests handled by DevFlow.",
		},
		[]string{"method", "route", "status"},
	)
	httpRequestDuration := prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "devflow_http_request_duration_seconds",
			Help:    "HTTP request duration in seconds.",
			Buckets: HTTPDurationBuckets,
		},
		[]string{"method", "route"},
	)
	cacheOpsTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "devflow_cache_ops_total",
			Help: "Total number of Redis cache operations.",
		},
		[]string{"op", "result"},
	)
	mqPublishTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "devflow_mq_publish_total",
			Help: "Total number of RabbitMQ message publish attempts.",
		},
		[]string{"queue", "result"},
	)
	mqConsumeTotal := prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "devflow_mq_consume_total",
			Help: "Total number of RabbitMQ message consumption outcomes.",
		},
		[]string{"queue", "result"},
	)

	registry.MustRegister(
		httpRequestsTotal,
		httpRequestDuration,
		cacheOpsTotal,
		mqPublishTotal,
		mqConsumeTotal,
	)

	m := &Metrics{
		registry:            registry,
		httpRequestsTotal:   httpRequestsTotal,
		httpRequestDuration: httpRequestDuration,
		cacheOpsTotal:       cacheOpsTotal,
		mqPublishTotal:      mqPublishTotal,
		mqConsumeTotal:      mqConsumeTotal,
	}
	m.initFixedSeries()
	return m
}

func (m *Metrics) initFixedSeries() {
	for _, pair := range [][2]string{
		{CacheOpGet, CacheResultHit},
		{CacheOpGet, CacheResultMiss},
		{CacheOpGet, CacheResultError},
		{CacheOpSet, CacheResultOK},
		{CacheOpSet, CacheResultError},
		{CacheOpDel, CacheResultOK},
		{CacheOpDel, CacheResultError},
	} {
		m.cacheOpsTotal.WithLabelValues(pair[0], pair[1]).Add(0)
	}

	for _, queue := range []string{queueFeedDistribute, queueNotificationCreate} {
		m.mqPublishTotal.WithLabelValues(queue, MQResultOK).Add(0)
		m.mqPublishTotal.WithLabelValues(queue, MQResultError).Add(0)
	}

	m.mqConsumeTotal.WithLabelValues(queueFeedDistribute, MQResultOK).Add(0)
	m.mqConsumeTotal.WithLabelValues(queueFeedDistribute, MQResultError).Add(0)
	m.mqConsumeTotal.WithLabelValues(queueNotificationCreate, MQResultOK).Add(0)
	m.mqConsumeTotal.WithLabelValues(queueNotificationCreate, MQResultError).Add(0)
	m.mqConsumeTotal.WithLabelValues(queueNotificationCreate, MQResultDuplicate).Add(0)
}

// Default returns the process-wide Metrics instance.
func Default() *Metrics {
	return defaultMetrics
}

// Registry returns the underlying Prometheus registry.
func (m *Metrics) Registry() *prometheus.Registry {
	return m.registry
}

// RegisterDBStats registers go_sql_* pool metrics for sqlDB under dbName.
func (m *Metrics) RegisterDBStats(sqlDB *sql.DB, dbName string) error {
	if m == nil || sqlDB == nil {
		return nil
	}
	err := m.registry.Register(collectors.NewDBStatsCollector(sqlDB, dbName))
	var alreadyRegistered prometheus.AlreadyRegisteredError
	if errors.As(err, &alreadyRegistered) {
		return nil
	}
	return err
}

// ObserveHTTPRequest records HTTP request count and duration using a route template label.
func (m *Metrics) ObserveHTTPRequest(method, route string, status int, d time.Duration) {
	if m == nil {
		return
	}
	m.httpRequestsTotal.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	m.httpRequestDuration.WithLabelValues(method, route).Observe(d.Seconds())
}

// RecordCacheOp increments devflow_cache_ops_total for op and result.
func (m *Metrics) RecordCacheOp(op, result string) {
	if m == nil {
		return
	}
	m.cacheOpsTotal.WithLabelValues(op, result).Inc()
}

// RecordMQPublish increments devflow_mq_publish_total for queue and result.
func (m *Metrics) RecordMQPublish(queue, result string) {
	if m == nil {
		return
	}
	m.mqPublishTotal.WithLabelValues(queue, result).Inc()
}

// RecordMQConsume increments devflow_mq_consume_total for queue and result.
func (m *Metrics) RecordMQConsume(queue, result string) {
	if m == nil {
		return
	}
	m.mqConsumeTotal.WithLabelValues(queue, result).Inc()
}

// CacheOpCount returns the current value of devflow_cache_ops_total for op and result.
func (m *Metrics) CacheOpCount(op, result string) float64 {
	return counterValue(m.cacheOpsTotal.WithLabelValues(op, result))
}

// MQPublishCount returns the current value of devflow_mq_publish_total for queue and result.
func (m *Metrics) MQPublishCount(queue, result string) float64 {
	return counterValue(m.mqPublishTotal.WithLabelValues(queue, result))
}

// MQConsumeCount returns the current value of devflow_mq_consume_total for queue and result.
func (m *Metrics) MQConsumeCount(queue, result string) float64 {
	return counterValue(m.mqConsumeTotal.WithLabelValues(queue, result))
}

// Handler returns the Prometheus HTTP handler serving m's registry.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func counterValue(counter prometheus.Counter) float64 {
	var metric dto.Metric
	if err := counter.Write(&metric); err != nil || metric.Counter == nil {
		return 0
	}
	return metric.Counter.GetValue()
}

// RegisterDBStats registers go_sql_* pool metrics on the default Metrics instance.
func RegisterDBStats(sqlDB *sql.DB, dbName string) error {
	return defaultMetrics.RegisterDBStats(sqlDB, dbName)
}

// ObserveHTTPRequest records HTTP request count and duration on the default Metrics instance.
func ObserveHTTPRequest(method, route string, status int, d time.Duration) {
	defaultMetrics.ObserveHTTPRequest(method, route, status, d)
}

// RecordCacheOp records a cache operation on the default Metrics instance.
func RecordCacheOp(op, result string) {
	defaultMetrics.RecordCacheOp(op, result)
}

// RecordMQPublish records an MQ publish attempt on the default Metrics instance.
func RecordMQPublish(queue, result string) {
	defaultMetrics.RecordMQPublish(queue, result)
}

// RecordMQConsume records an MQ consumption outcome on the default Metrics instance.
func RecordMQConsume(queue, result string) {
	defaultMetrics.RecordMQConsume(queue, result)
}

// Handler returns the HTTP handler for the default Metrics instance.
func Handler() http.Handler {
	return defaultMetrics.Handler()
}
