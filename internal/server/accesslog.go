package server

import (
	"net"
	"net/http"
	"time"
)

// accessLogResponseWriter запоминает статус и размер ответа для access-log и
// сохраняет поддержку http.Flusher (SSE-watch etcd).
type accessLogResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *accessLogResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *accessLogResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

// Flush проксирует http.Flusher для SSE-потоков.
func (w *accessLogResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap позволяет http.ResponseController добраться до исходного writer'а.
func (w *accessLogResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// accessLogMiddleware пишет строку access-log на каждый HTTP-запрос, кроме
// служебных /metrics и /healthz. Формат (одна строка, поля экранированы):
//
//	access remote=<ip> method=<M> path="<escaped path>" status=<код> bytes=<N> dur_ms=<...> user=<login|-> ua="<...>"
//
// Query-строка не логируется. Путь берётся в percent-encoded виде и обрезается
// (сканеры шлют мусор/управляющие символы — строка журнала не должна ломаться).
// Для авторизованных запросов в user попадает логин владельца сессии.
func (s *Server) accessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == "/metrics" || path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &accessLogResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		user := "-"
		if u, _, ok := s.authenticate(r); ok {
			user = u.Login
		}
		logf := s.logAccessf
		if logf == nil {
			logf = defaultAccessLogf
		}
		logf("access remote=%s method=%s path=%q status=%d bytes=%d dur_ms=%.1f user=%s ua=%q",
			remoteIP(r), r.Method, truncateRunes(path, 256), rec.status, rec.bytes,
			float64(time.Since(start).Microseconds())/1000.0, user, truncateRunes(r.UserAgent(), 120))
	})
}

// remoteIP — IP клиента из RemoteAddr без порта.
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if host == "" {
		return "-"
	}
	return host
}

// truncateRunes обрезает строку до n рун, добавляя многоточие.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
