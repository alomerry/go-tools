package dog

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestUnaryServerInterceptorWiresTraceAndStatus(t *testing.T) {
	last := observe(t)
	interceptor := UnaryServerInterceptor(func(*grpc.UnaryServerInfo) string { return "" })
	info := &grpc.UnaryServerInfo{FullMethod: "/backend.svc.Svc/Method"}

	_, err := interceptor(context.Background(), nil, info, func(ctx context.Context, req any) (any, error) {
		if TraceIdFromCtx(ctx) == "" {
			t.Error("handler ctx should carry a trace id")
		}
		return nil, status.Error(codes.InvalidArgument, "bad req")
	})
	if err == nil {
		t.Fatal("handler error should be returned")
	}

	tr := last()
	if tr == nil {
		t.Fatal("transaction should be completed")
	}
	if tr.status != ERROR {
		t.Fatalf("status = %q, want %q", tr.status, ERROR)
	}
	if tr.data["grpc_code"] != codes.InvalidArgument.String() {
		t.Fatalf("grpc_code = %q, want %q", tr.data["grpc_code"], codes.InvalidArgument.String())
	}
	if tr.data["error"] == "" {
		t.Fatal("error data should be recorded")
	}
}

func TestUnaryServerInterceptorSuccess(t *testing.T) {
	last := observe(t)
	interceptor := UnaryServerInterceptor(func(*grpc.UnaryServerInfo) string { return "normalized" })
	_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x.Y/Z"},
		func(ctx context.Context, req any) (any, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	tr := last()
	if tr.status != "" {
		t.Fatalf("status = %q, want unset on success", tr.status)
	}
	if tr.data["grpc_code"] != codes.OK.String() {
		t.Fatalf("grpc_code = %q, want OK", tr.data["grpc_code"])
	}
}

func TestUnaryServerInterceptorRepanicsAfterComplete(t *testing.T) {
	last := observe(t)
	interceptor := UnaryServerInterceptor(nil)
	defer func() {
		if recover() == nil {
			t.Fatal("panic should be re-thrown")
		}
		tr := last()
		if tr == nil || tr.status != ERROR {
			t.Fatalf("transaction should be completed as error, got %+v", tr)
		}
	}()
	_, _ = interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/x.Y/Z"},
		func(ctx context.Context, req any) (any, error) { panic("boom") })
}

func TestTraceContextTravelsThroughGRPCMetadata(t *testing.T) {
	incoming := metadata.NewIncomingContext(context.Background(), metadata.Pairs(traceparentHeader, validParent))
	ctx := ContextFromIncomingMetadata(incoming)

	tx, nctx := NewTransactionWithCtx(ctx, "RPC", "/svc/Method")
	if tx.TraceId() != validTraceId {
		t.Fatalf("trace id = %q, want upstream %q", tx.TraceId(), validTraceId)
	}

	md := OutgoingGRPCMetadata(nctx)
	if got := md.Get(traceparentHeader); len(got) != 1 {
		t.Fatalf("outgoing traceparent = %v, want one value", got)
	}
	sc, ok := parseTraceparent(md.Get(traceparentHeader)[0])
	if !ok || sc.TraceID().String() != validTraceId {
		t.Fatalf("outgoing traceparent should keep trace id, got %v", md.Get(traceparentHeader))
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
	ctx := ContextFromIncomingMetadata(context.Background()) // 无 metadata
	if got := ctx.Value("x-trace-id"); got != nil {
		t.Fatalf("unexpected trace id: %v", got)
	}
}
