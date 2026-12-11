package dog

import (
	"context"
	"testing"

	"github.com/alomerry/go-tools/static/cons"
	"github.com/rs/xid"
)

func TestNewTransactionInjectsTraceId(t *testing.T) {
	tx, ctx := NewTransactionWithCtx(context.Background(), "URL", "GET /x")
	if tx == nil {
		t.Fatal("transaction should not be nil")
	}
	tid := tx.TraceId()
	if tid == "" {
		t.Fatal("trace id should not be empty even when sdk is not initialized")
	}
	if got := ctx.Value(cons.TraceIdKey); got != tid {
		t.Fatalf("ctx trace id = %v, want %v", got, tid)
	}
	if got := TraceIdFromCtx(ctx); got != tid {
		t.Fatalf("TraceIdFromCtx = %q, want %q", got, tid)
	}
	if newTraceId := xid.New().String(); len(tid) != len(newTraceId) {
		t.Fatalf("uninitialized trace id should fall back to xid length %d, got %q", len(newTraceId), tid)
	}

	tx.Complete()
	tx.Complete() // 幂等，不 panic
}

func TestTraceIdFromCtxFallsBackToCtxValue(t *testing.T) {
	ctx := context.WithValue(context.Background(), cons.TraceIdKey, "ctx-only")
	if got := TraceIdFromCtx(ctx); got != "ctx-only" {
		t.Fatalf("TraceIdFromCtx = %q, want ctx-only", got)
	}
	if TransactionFromCtx(ctx) != nil {
		t.Fatal("ctx without transaction should yield nil transaction")
	}
	if got := TraceIdFromCtx(context.Background()); got != "" {
		t.Fatalf("empty ctx trace id = %q, want empty", got)
	}
	if got := TraceIdFromCtx(nil); got != "" {
		t.Fatalf("nil ctx trace id = %q, want empty", got)
	}
}

func TestTransactionInheritsParentTraceId(t *testing.T) {
	parent, pctx := NewTransactionWithCtx(context.Background(), "URL", "GET /a")
	child, cctx := NewTransactionWithCtx(pctx, "RPC", "/svc/Method")
	if child.TraceId() != parent.TraceId() {
		t.Fatalf("child trace id = %q, want inherit %q", child.TraceId(), parent.TraceId())
	}
	if got := cctx.Value(cons.TraceIdKey); got != parent.TraceId() {
		t.Fatalf("child ctx trace id = %v, want %v", got, parent.TraceId())
	}
}

func TestNilCtxIsSafe(t *testing.T) {
	tx, _ := NewTransactionWithCtx(nil, "URL", "GET /nil") //nolint:staticcheck // 显式验证 nil ctx 不 panic
	if tx == nil || tx.TraceId() == "" {
		t.Fatal("nil ctx should still produce a transaction with trace id")
	}
	if TransactionFromCtx(nil) != nil {
		t.Fatal("TransactionFromCtx(nil) should be nil")
	}
	AddData(nil, "v") // 空操作
	tx.Complete()
}

func TestShutdownWithoutInitIsNoop(t *testing.T) {
	Shutdown()
}

func TestStatusConstantsMatchDogSDK(t *testing.T) {
	if SUCCESS != "0" {
		t.Fatalf("SUCCESS = %q, want 0", SUCCESS)
	}
	if ERROR != "error" {
		t.Fatalf("ERROR = %q, want error", ERROR)
	}
}
