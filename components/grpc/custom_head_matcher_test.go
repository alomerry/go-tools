package grpc

import (
	"testing"

	"github.com/alomerry/go-tools/static/cons"
)

// TestCustomMatcherCanonicalCase 钉住 grpc-gateway 的 canonical 化行为：matcher
// 收到的是 "Traceparent"/"Tracestate"/"X-Trace-Id"，必须命中并回小写 key。
func TestCustomMatcherCanonicalCase(t *testing.T) {
	cases := []struct{ in, want string }{
		{"traceparent", "traceparent"},
		{"Traceparent", "traceparent"},
		{"TRACEPARENT", "traceparent"},
		{"tracestate", "tracestate"},
		{"Tracestate", "tracestate"},
		{"TRACESTATE", "tracestate"},
		{"x-trace-id", cons.TraceIdKey},
		{"X-Trace-Id", cons.TraceIdKey},
		{"X-TRACE-ID", cons.TraceIdKey},
	}
	for _, c := range cases {
		got, ok := CustomMatcher(c.in)
		if !ok {
			t.Fatalf("CustomMatcher(%q) not matched, want %q", c.in, c.want)
		}
		if got != c.want {
			t.Fatalf("CustomMatcher(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestCustomMatcherDefaults 未登记的头仍走 DefaultHeaderMatcher（既定行为不变）。
func TestCustomMatcherDefaults(t *testing.T) {
	if got, ok := CustomMatcher("X-Custom"); ok {
		t.Fatalf("unregistered header should be dropped, got (%q,true)", got)
	}
	if _, ok := CustomMatcher("Grpc-Metadata-X-Foo"); !ok {
		t.Fatal("Grpc-Metadata- prefixed header should still pass through")
	}
}
