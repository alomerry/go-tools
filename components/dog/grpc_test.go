package dog

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"
)

func TestTraceContextTravelsThroughGRPCMetadata(t *testing.T) {
	incoming := metadata.NewIncomingContext(context.Background(), metadata.Pairs(traceparentHeader, validParent))
	ctx := ContextFromIncomingMetadata(incoming)

	tx, nctx := NewTransactionWithCtx(ctx, "RPC", "/svc/Method")
	if tx.TraceId() != validTraceId {
		t.Fatalf("trace id = %q, want upstream %q", tx.TraceId(), validTraceId)
	}

	md := OutgoingGRPCMetadata(nctx)
	got := md.Get(traceparentHeader)
	if len(got) != 1 {
		t.Fatalf("outgoing traceparent = %v, want one value", got)
	}
	// 出站 traceparent 必须能被复用同一 propagator 解析回同一 trace id。
	echoed := ContextFromIncomingMetadata(metadata.NewIncomingContext(context.Background(), metadata.Pairs(traceparentHeader, got[0])))
	if tid := TraceIdFromCtx(echoed); tid != validTraceId {
		t.Fatalf("echoed trace id = %q, want %q", tid, validTraceId)
	}

	// 已有有效 span 时不再重复提取（避免打断父关系）
	same := ContextFromIncomingMetadata(nctx)
	if spanTraceId(same) != spanTraceId(nctx) {
		t.Fatal("existing span should be preserved")
	}
	if md := OutgoingGRPCMetadata(context.Background()); md != nil {
		t.Fatalf("ctx without trace id should not inject metadata, got %v", md)
	}
}

func TestIncomingMetadataWithoutTraceparent(t *testing.T) {
	if got := ContextFromIncomingMetadata(context.Background()).Value("x-trace-id"); got != nil {
		t.Fatalf("unexpected trace id: %v", got)
	}

	// 带 tracestate 的 traceparent：tracestate 透传到出站 metadata
	md := metadata.Pairs(
		traceparentHeader, validParent,
		tracestateHeader, "vendor=value",
	)
	ctx := ContextFromIncomingMetadata(metadata.NewIncomingContext(context.Background(), md))
	if got := TraceStateFromCtx(ctx); got != "vendor=value" {
		t.Fatalf("tracestate = %q, want vendor=value", got)
	}
	out := OutgoingGRPCMetadata(ctx)
	if got := out.Get(tracestateHeader); len(got) != 1 || got[0] != "vendor=value" {
		t.Fatalf("outgoing tracestate = %v, want vendor=value", got)
	}
}
