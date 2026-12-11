package dog

import (
	"context"
	"strings"
	"testing"

	"github.com/alomerry/go-tools/static/cons"
)

const (
	validTraceId = "4bf92f3577b34da6a3ce929d0e0e4736"
	validParent  = "00-" + validTraceId + "-00f067aa0ba902b7-01"
)

func TestIsTraceId(t *testing.T) {
	cases := map[string]bool{
		validTraceId:                       true,
		"00000000000000000000000000000000": false,
		"4BF92F3577B34DA6A3CE929D0E0E4736": false,
		"4bf92f3577b34da6a3ce929d0e0e473":  false, // 31 位
		"zbf92f3577b34da6a3ce929d0e0e4736": false,
		"":                                 false,
	}
	for in, want := range cases {
		if got := IsTraceId(in); got != want {
			t.Fatalf("IsTraceId(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestContextWithTraceIdRootsTrace(t *testing.T) {
	ctx := ContextWithTraceId(context.Background(), validTraceId)
	if got := ctx.Value(cons.TraceIdKey); got != validTraceId {
		t.Fatalf("ctx trace id = %v, want %v", got, validTraceId)
	}

	tx, nctx := NewTransactionWithCtx(ctx, "URL", "GET /api")
	if tx.TraceId() != validTraceId {
		t.Fatalf("transaction trace id = %q, want rooted %q", tx.TraceId(), validTraceId)
	}
	if got := nctx.Value(cons.TraceIdKey); got != validTraceId {
		t.Fatalf("nested ctx trace id = %v, want %v", got, validTraceId)
	}

	// 非法 id 原样返回（不注入伪 trace）
	bad := ContextWithTraceId(context.Background(), "not-a-trace-id")
	if bad.Value(cons.TraceIdKey) != nil {
		t.Fatal("invalid trace id should not be injected")
	}
}

func TestContextWithTraceparentState(t *testing.T) {
	ctx := contextWithTraceparentState(context.Background(), validParent, "")
	if got := ctx.Value(cons.TraceIdKey); got != validTraceId {
		t.Fatalf("ctx trace id = %v, want %v", got, validTraceId)
	}
	tx, _ := NewTransactionWithCtx(ctx, "RPC", "/svc/Method")
	if tx.TraceId() != validTraceId {
		t.Fatalf("transaction trace id = %q, want %q", tx.TraceId(), validTraceId)
	}

	for _, bad := range []string{
		"",
		"00-" + validTraceId + "-00f067aa0ba902b7",                // 缺 flags
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", // 全 0 trace id
		"00-" + validTraceId + "-0000000000000000-01",             // 全 0 span id
		"00-" + validTraceId + "-00f067aa0ba902b7-0",              // flags 长度错
		"00-" + validTraceId + "-00f067aa0ba902b7-01-extra",       // 段数错
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01", // 大写 trace id
	} {
		if got := contextWithTraceparentState(context.Background(), bad, "").Value(cons.TraceIdKey); got != nil {
			t.Fatalf("invalid traceparent %q should be ignored, got %v", bad, got)
		}
	}
}

func TestTraceparentFromCtx(t *testing.T) {
	if got := TraceparentFromCtx(nil); got != "" {
		t.Fatalf("nil ctx traceparent = %q, want empty", got)
	}
	if got := TraceparentFromCtx(context.Background()); got != "" {
		t.Fatalf("empty ctx traceparent = %q, want empty", got)
	}

	// 只有 cons.TraceIdKey（SDK 未初始化）时合成结构合法的 traceparent
	ctx := context.WithValue(context.Background(), cons.TraceIdKey, validTraceId)
	tp := TraceparentFromCtx(ctx)
	parts := strings.Split(tp, "-")
	if len(parts) != 4 || parts[0] != "00" || parts[1] != validTraceId {
		t.Fatalf("synthesized traceparent = %q, want 00-%s-<spanid>-<flags>", tp, validTraceId)
	}
	if parts[2] == strings.Repeat("0", 16) {
		t.Fatalf("synthesized span id must not be all zero: %q", tp)
	}
	if tid := TraceIdFromCtx(contextWithTraceparentState(context.Background(), tp, "")); tid != validTraceId {
		t.Fatalf("synthesized traceparent should round-trip, got %q", tid)
	}

	// 继承远程父后，子事务的出站 traceparent 保持同一 trace id
	ctx = contextWithTraceparentState(context.Background(), validParent, "")
	_, cctx := NewTransactionWithCtx(ctx, "URL", "GET /downstream")
	childTp := TraceparentFromCtx(cctx)
	childParts := strings.Split(childTp, "-")
	if len(childParts) != 4 || childParts[1] != validTraceId {
		t.Fatalf("child traceparent = %q, want same trace id", childTp)
	}
}
