// Package metrics — Prometheus-метрики портала Gamma-IaaS demo.
package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// Metrics — набор метрик с отдельным реестром (удобно для тестов).
type Metrics struct {
	reg          *prometheus.Registry
	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
}

// New создаёт метрики и регистрирует scrape-коллектор операций из хранилища.
func New(st store.Store) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gamma_http_requests_total",
			Help: "Количество HTTP-запросов к порталу",
		}, []string{"method", "code"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gamma_http_request_duration_seconds",
			Help:    "Длительность HTTP-запросов портала",
			Buckets: prometheus.DefBuckets,
		}, []string{"method"}),
	}
	m.reg.MustRegister(m.httpRequests, m.httpDuration)
	if st != nil {
		m.reg.MustRegister(&operationCollector{st: st})
	}
	return m
}

// Handler отдаёт /metrics в формате Prometheus.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// Wrap оборачивает handler, считая запросы и длительность.
func (m *Metrics) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		m.httpRequests.WithLabelValues(r.Method, strconv.Itoa(rec.status)).Inc()
		m.httpDuration.WithLabelValues(r.Method).Observe(time.Since(start).Seconds())
	})
}

// statusRecorder запоминает статус ответа и сохраняет поддержку Flusher (SSE).
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush проксирует http.Flusher для SSE-потоков.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// operationCollector считает операции провижининга по типу и статусу на момент scrape.
type operationCollector struct {
	st store.Store
}

var opDesc = prometheus.NewDesc(
	"gamma_operations",
	"Количество операций провижининга по типу и статусу",
	[]string{"type", "status"}, nil,
)

func (c *operationCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- opDesc
}

func (c *operationCollector) Collect(ch chan<- prometheus.Metric) {
	statuses := []domain.OperationStatus{
		domain.OpPending, domain.OpProvisioning, domain.OpActive,
		domain.OpError, domain.OpDeleting, domain.OpDeleted,
	}
	counts := make(map[[2]string]float64)
	for _, st := range statuses {
		ops, err := c.st.ListOperationsByStatus(st)
		if err != nil {
			continue
		}
		for _, op := range ops {
			t := op.Type
			if t == "" {
				t = "unknown"
			}
			counts[[2]string{t, string(op.Status)}]++
		}
	}
	for k, v := range counts {
		ch <- prometheus.MustNewConstMetric(opDesc, prometheus.GaugeValue, v, k[0], k[1])
	}
}
