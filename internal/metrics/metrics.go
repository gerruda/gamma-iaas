// Package metrics — Prometheus-метрики портала Gamma-IaaS demo.
package metrics

import (
	"net/http"
	"strconv"
	"strings"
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
		}, []string{"method", "code", "route"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gamma_http_request_duration_seconds",
			Help:    "Длительность HTTP-запросов портала",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route"}),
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

// Wrap оборачивает handler, считая запросы и длительность. Метка route —
// нормализованный маршрут (без ID/ключей), чтобы в Grafana было видно, какие
// страницы/API используются, и можно было отфильтровать служебный /metrics.
func (m *Metrics) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := normalizeRoute(r.URL.Path)
		m.httpRequests.WithLabelValues(r.Method, strconv.Itoa(rec.status), route).Inc()
		m.httpDuration.WithLabelValues(r.Method, route).Observe(time.Since(start).Seconds())
	})
}

// normalizeRoute сводит путь запроса к шаблону маршрута:
//   - статические/известные пути возвращаются как есть ("/", "/login", "/metrics",
//     "/api/ai/chat", ...);
//   - ID/ключи заменяются на {id}/{key} ("/services/{id}", "/api/services/{id}/etcd/{key}", ...);
//   - /static/* — один бакет; всё неизвестное (сканеры) — "other" (без роста кардинальности).
func normalizeRoute(path string) string {
	switch path {
	case "/", "/login", "/healthz", "/metrics",
		"/api/login", "/api/logout", "/api/me", "/api/groups",
		"/api/services", "/api/operations", "/api/ai/chat",
		"/api/reconcile", "/api/onboarding":
		return path
	}
	if strings.HasPrefix(path, "/static/") {
		return "/static/*"
	}
	seg := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(seg) == 2 && seg[0] == "services":
		return "/services/{id}"
	case len(seg) == 3 && seg[0] == "api" && seg[1] == "services":
		return "/api/services/{id}"
	case len(seg) == 4 && seg[0] == "api" && seg[1] == "services":
		switch seg[3] {
		case "etcd", "resources":
			return "/api/services/{id}/" + seg[3]
		}
	case len(seg) == 5 && seg[0] == "api" && seg[1] == "services" && seg[3] == "etcd":
		if seg[4] == "watch" {
			return "/api/services/{id}/etcd/watch"
		}
		return "/api/services/{id}/etcd/{key}"
	case len(seg) == 3 && seg[0] == "api" && seg[1] == "resources":
		return "/api/resources/{id}"
	case len(seg) == 4 && seg[0] == "api" && seg[1] == "pods" && seg[3] == "logs":
		return "/api/pods/{id}/logs"
	case len(seg) == 3 && seg[0] == "api" && seg[1] == "operations":
		return "/api/operations/{id}"
	case len(seg) == 4 && seg[0] == "api" && seg[1] == "operations" && seg[3] == "retry":
		return "/api/operations/{id}/retry"
	}
	return "other"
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
