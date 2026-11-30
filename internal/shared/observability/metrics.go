// Package observability owns the Prometheus registry, HTTP instrumentation,
// operational collectors, tracing, and structured logging setup. Labels never
// carry user, payment, or token identifiers.
package observability

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// NewRegistry returns a registry with Go runtime and process collectors.
func NewRegistry() *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return registry
}

// HTTPMetrics records request latency by method, route template, and status.
// Unmatched paths share one label value so scanners cannot explode
// cardinality.
func HTTPMetrics(registerer prometheus.Registerer) gin.HandlerFunc {
	requests := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_server_requests_seconds",
		Help:    "HTTP server request latency by method, route template, and status.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.2, 0.3, 0.5, 1, 2.5, 5},
	}, []string{"method", "uri", "status"})
	registerer.MustRegister(requests)
	return func(c *gin.Context) {
		started := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "UNMATCHED"
		}
		requests.WithLabelValues(methodLabel(c.Request.Method), route, strconv.Itoa(c.Writer.Status())).Observe(time.Since(started).Seconds())
	}
}

// methodLabel bounds the method label: net/http accepts any token as a
// method, so unknown values collapse into one series.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}

// QueueDepthFunc reports message counts per queue name.
type QueueDepthFunc func(ctx context.Context) (map[string]int, error)

// OperationalCollector reads outbox backlog, projection lag, pool statistics,
// and broker queue depths at scrape time with a bounded timeout. Failures are
// logged and the affected series are omitted instead of failing the scrape.
type OperationalCollector struct {
	pool        *pgxpool.Pool
	queueDepths QueueDepthFunc
	queueRoles  map[string]string
	timeout     time.Duration
	logger      *slog.Logger

	mu          sync.Mutex
	cachedAt    time.Time
	cachedDepth map[string]int

	outboxPending    *prometheus.Desc
	outboxParked     *prometheus.Desc
	outboxLag        *prometheus.Desc
	outboxPublishLag *prometheus.Desc
	projectionLag    *prometheus.Desc
	queueMessages    *prometheus.Desc
	poolTotal        *prometheus.Desc
	poolIdle         *prometheus.Desc
	poolAcquired     *prometheus.Desc
	poolMax          *prometheus.Desc
	poolAcquires     *prometheus.Desc
	poolWaitTotal    *prometheus.Desc
	poolWaitTimeSe   *prometheus.Desc
}

// ParkedAttempts matches the relay's parking threshold.
const ParkedAttempts = 25

// NewOperationalCollector builds the collector. queueDepths may be nil when no
// broker is configured; queueRoles maps queue names to a role label such as
// "main" or "dlq".
func NewOperationalCollector(pool *pgxpool.Pool, queueDepths QueueDepthFunc, queueRoles map[string]string, logger *slog.Logger) *OperationalCollector {
	if logger == nil {
		logger = slog.Default()
	}
	return &OperationalCollector{
		pool: pool, queueDepths: queueDepths, queueRoles: queueRoles, timeout: 2 * time.Second, logger: logger,
		outboxPending:    prometheus.NewDesc("payments_outbox_pending", "Unpublished outbox rows still eligible for relay.", nil, nil),
		outboxParked:     prometheus.NewDesc("payments_outbox_parked", "Unpublished outbox rows parked after exhausting relay attempts.", nil, nil),
		outboxLag:        prometheus.NewDesc("payments_outbox_lag_seconds", "Age of the oldest unpublished outbox row.", nil, nil),
		outboxPublishLag: prometheus.NewDesc("payments_outbox_publish_lag_seconds", "Maximum publish delay among rows published during the previous hour.", nil, nil),
		projectionLag:    prometheus.NewDesc("projection_lag", "Event-store positions not yet applied by an async projection.", []string{"projection"}, nil),
		queueMessages:    prometheus.NewDesc("payments_queue_messages", "Ready messages in a broker queue.", []string{"queue", "role"}, nil),
		poolTotal:        prometheus.NewDesc("pgxpool_total_conns", "Total PostgreSQL pool connections.", nil, nil),
		poolIdle:         prometheus.NewDesc("pgxpool_idle_conns", "Idle PostgreSQL pool connections.", nil, nil),
		poolAcquired:     prometheus.NewDesc("pgxpool_acquired_conns", "PostgreSQL pool connections in use.", nil, nil),
		poolMax:          prometheus.NewDesc("pgxpool_max_conns", "Configured maximum PostgreSQL pool size.", nil, nil),
		poolAcquires:     prometheus.NewDesc("pgxpool_acquire_total", "Successful PostgreSQL pool acquisitions.", nil, nil),
		poolWaitTotal:    prometheus.NewDesc("pgxpool_empty_acquire_total", "Acquisitions that waited because the pool was empty.", nil, nil),
		poolWaitTimeSe:   prometheus.NewDesc("pgxpool_acquire_duration_seconds_total", "Cumulative time spent acquiring PostgreSQL connections.", nil, nil),
	}
}

// Describe implements prometheus.Collector.
func (c *OperationalCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.outboxPending, c.outboxParked, c.outboxLag, c.outboxPublishLag, c.projectionLag, c.queueMessages,
		c.poolTotal, c.poolIdle, c.poolAcquired, c.poolMax, c.poolAcquires, c.poolWaitTotal, c.poolWaitTimeSe} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *OperationalCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	if c.pool != nil {
		stat := c.pool.Stat()
		ch <- prometheus.MustNewConstMetric(c.poolTotal, prometheus.GaugeValue, float64(stat.TotalConns()))
		ch <- prometheus.MustNewConstMetric(c.poolIdle, prometheus.GaugeValue, float64(stat.IdleConns()))
		ch <- prometheus.MustNewConstMetric(c.poolAcquired, prometheus.GaugeValue, float64(stat.AcquiredConns()))
		ch <- prometheus.MustNewConstMetric(c.poolMax, prometheus.GaugeValue, float64(stat.MaxConns()))
		ch <- prometheus.MustNewConstMetric(c.poolAcquires, prometheus.CounterValue, float64(stat.AcquireCount()))
		ch <- prometheus.MustNewConstMetric(c.poolWaitTotal, prometheus.CounterValue, float64(stat.EmptyAcquireCount()))
		ch <- prometheus.MustNewConstMetric(c.poolWaitTimeSe, prometheus.CounterValue, stat.AcquireDuration().Seconds())
		c.collectDatabase(ctx, ch)
	}
	c.collectQueues(ch)
}

func (c *OperationalCollector) collectDatabase(ctx context.Context, ch chan<- prometheus.Metric) {
	var pending, parked int64
	var lagSeconds, publishLagSeconds float64
	err := c.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE published_at IS NULL AND attempts < $1),
			COUNT(*) FILTER (WHERE published_at IS NULL AND attempts >= $1),
			COALESCE(EXTRACT(EPOCH FROM (NOW() - MIN(occurred_at) FILTER (WHERE published_at IS NULL AND attempts < $1))), 0)::float8,
			COALESCE(MAX(EXTRACT(EPOCH FROM (published_at - occurred_at))) FILTER (WHERE published_at >= NOW() - INTERVAL '1 hour'), 0)::float8
		FROM outbox_events`, ParkedAttempts).Scan(&pending, &parked, &lagSeconds, &publishLagSeconds)
	if err != nil {
		c.logger.Warn("metrics: outbox backlog query failed", "error", err)
	} else {
		ch <- prometheus.MustNewConstMetric(c.outboxPending, prometheus.GaugeValue, float64(pending))
		ch <- prometheus.MustNewConstMetric(c.outboxParked, prometheus.GaugeValue, float64(parked))
		ch <- prometheus.MustNewConstMetric(c.outboxLag, prometheus.GaugeValue, lagSeconds)
		ch <- prometheus.MustNewConstMetric(c.outboxPublishLag, prometheus.GaugeValue, publishLagSeconds)
	}
	rows, err := c.pool.Query(ctx, `
		SELECT p.projection, GREATEST(COALESCE((SELECT MAX(global_position) FROM event_store), 0) - p.last_position, 0)
		FROM projection_checkpoints p ORDER BY p.projection`)
	if err != nil {
		c.logger.Warn("metrics: projection lag query failed", "error", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var lag int64
		if err := rows.Scan(&name, &lag); err != nil {
			c.logger.Warn("metrics: projection lag scan failed", "error", err)
			return
		}
		ch <- prometheus.MustNewConstMetric(c.projectionLag, prometheus.GaugeValue, float64(lag), name)
	}
	if err := rows.Err(); err != nil {
		c.logger.Warn("metrics: projection lag rows failed", "error", err)
	}
}

// collectQueues caches broker depths for ten seconds so frequent scrapes do
// not open a broker connection each time.
func (c *OperationalCollector) collectQueues(ch chan<- prometheus.Metric) {
	if c.queueDepths == nil {
		return
	}
	c.mu.Lock()
	depths := c.cachedDepth
	if c.cachedAt.IsZero() || time.Since(c.cachedAt) > 10*time.Second {
		// The broker probe opens its own connection, so it gets its own
		// budget instead of whatever the database queries left over.
		ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
		fresh, err := c.queueDepths(ctx)
		cancel()
		if err != nil {
			// Failures are not cached: the next scrape retries.
			c.logger.Warn("metrics: broker queue depth failed", "error", err)
			depths = nil
		} else {
			depths = fresh
			c.cachedDepth, c.cachedAt = fresh, time.Now()
		}
	}
	c.mu.Unlock()
	for queue, count := range depths {
		role := c.queueRoles[queue]
		if role == "" {
			role = "other"
		}
		ch <- prometheus.MustNewConstMetric(c.queueMessages, prometheus.GaugeValue, float64(count), queue, role)
	}
}
