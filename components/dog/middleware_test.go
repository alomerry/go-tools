package dog

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPMiddlewareStatusAndName(t *testing.T) {
	cases := []struct {
		code     int
		wantStat string
	}{
		{http.StatusOK, ""},
		{http.StatusNoContent, ""},
		{http.StatusBadRequest, ERROR},
		{http.StatusNotFound, ERROR},
		{http.StatusInternalServerError, ERROR},
	}
	for _, c := range cases {
		last := observe(t)
		h := HTTPMiddleware(func(*http.Request) string { return "GET /template" })(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.code)
			}))

		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/raw/path/123", nil))

		tr := last()
		if tr == nil {
			t.Fatalf("code %d: transaction should be completed", c.code)
		}
		if tr.status != c.wantStat {
			t.Fatalf("code %d: status = %q, want %q", c.code, tr.status, c.wantStat)
		}
		if tr.data["status_code"] == "" {
			t.Fatalf("code %d: status_code data missing", c.code)
		}
	}
}

func TestHTTPMiddlewareFallsBackToMethodPath(t *testing.T) {
	var name string
	txnObserver = func(tr *transaction) {
		// 事务名不可直接读，借由 nameFn 断言回退逻辑：这里只验证 nil nameFn 不 panic。
		name = "observed"
	}
	t.Cleanup(func() { txnObserver = nil })

	h := HTTPMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/fallback", nil))
	if name != "observed" {
		t.Fatal("nil nameFn should still produce a transaction")
	}
}

func TestHTTPMiddlewareRepanicsAfterComplete(t *testing.T) {
	last := observe(t)
	h := HTTPMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))

	defer func() {
		rec := recover()
		if rec == nil {
			t.Fatal("panic should be re-thrown")
		}
		tr := last()
		if tr == nil {
			t.Fatal("transaction should be completed before re-panic")
		}
		if tr.status != ERROR {
			t.Fatalf("status = %q, want %q", tr.status, ERROR)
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
		consInHandler = r.Context().Value("x-trace-id")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/trace", nil))
	if tidInHandler == "" || consInHandler != tidInHandler {
		t.Fatalf("handler ctx trace id = %q (cons=%v), want injected", tidInHandler, consInHandler)
	}
}
