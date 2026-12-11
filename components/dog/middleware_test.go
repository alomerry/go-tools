package dog

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alomerry/go-tools/static/cons"
)

func TestRequestName(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/fallback/path", nil)
	if got := requestName(req, nil); got != "POST /fallback/path" {
		t.Fatalf("nil nameFn name = %q, want METHOD path", got)
	}
	if got := requestName(req, func(*http.Request) string { return "" }); got != "POST /fallback/path" {
		t.Fatalf("empty nameFn name = %q, want METHOD path", got)
	}
	if got := requestName(req, func(*http.Request) string { return "POST /template" }); got != "POST /template" {
		t.Fatalf("nameFn name = %q, want POST /template", got)
	}
}

// TestHTTPMiddlewareStatusWriter 验证 statusWriter 的透传语义（状态码只在第一次
// WriteHeader/Write 时生效，隐式 200），这是事务状态判定的真实输入。
func TestHTTPMiddlewareStatusWriter(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    int
	}{
		{"explicit 500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, http.StatusInternalServerError},
		{"explicit 404", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }, http.StatusNotFound},
		{"implicit 200 on write", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }, http.StatusOK},
		{"first WriteHeader wins", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			w.WriteHeader(http.StatusInternalServerError)
		}, http.StatusUnauthorized},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		HTTPMiddleware(nil)(c.handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
		if rec.Code != c.want {
			t.Fatalf("%s: recorder code = %d, want %d", c.name, rec.Code, c.want)
		}
	}
}

func TestHTTPMiddlewareRepanicsAfterComplete(t *testing.T) {
	h := HTTPMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))

	defer func() {
		if rec := recover(); rec == nil {
			t.Fatal("panic should be re-thrown")
		}
	}()

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
}

// flushRecorder 记录 Flush 调用，验证 SSE 不被缓冲。
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed int
}

func (f *flushRecorder) Flush() { f.flushed++; f.ResponseRecorder.Flush() }

func TestHTTPMiddlewarePassesThroughFlush(t *testing.T) {
	h := HTTPMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: 1\n\n"))
		w.(http.Flusher).Flush()
	}))

	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v0/stream", nil))

	if rec.flushed == 0 {
		t.Fatal("Flush should be forwarded to the underlying ResponseWriter")
	}
	if rec.Body.Len() == 0 {
		t.Fatal("streaming body should be written through unbuffered")
	}
}

func TestHTTPMiddlewareTraceIdInRequestContext(t *testing.T) {
	var tidInHandler string
	var consInHandler any
	h := HTTPMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tidInHandler = TraceIdFromCtx(r.Context())
		consInHandler = r.Context().Value(cons.TraceIdKey)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/trace", nil))
	if tidInHandler == "" || consInHandler != tidInHandler {
		t.Fatalf("handler ctx trace id = %q (cons=%v), want injected", tidInHandler, consInHandler)
	}
}
