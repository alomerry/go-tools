package dog

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/alomerry/go-tools/static/cons"
	"github.com/rs/xid"
)

// observe 安装事务观测缝，捕获最后一个 Complete 的事务。
func observe(t *testing.T) func() *transaction {
	t.Helper()
	var got *transaction
	txnObserver = func(tr *transaction) { got = tr }
	t.Cleanup(func() { txnObserver = nil })
	return func() *transaction { return got }
}

func TestNewTransactionInjectsTraceId(t *testing.T) {
	last := observe(t)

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
	tx.Complete() // 重复 Complete 只观测一次
	if last() == nil {
		t.Fatal("Complete should notify observer")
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
	if TraceIdFromCtx(nil) != "" || TransactionFromCtx(nil) != nil {
		t.Fatal("nil ctx helpers should stay empty")
	}
	AddData(nil, "v") // 空操作
	tx.Complete()
}

func TestCompleteOnlyOnce(t *testing.T) {
	count := 0
	txnObserver = func(*transaction) { count++ }
	t.Cleanup(func() { txnObserver = nil })

	tx, _ := NewTransactionWithCtx(context.Background(), "URL", "GET /once")
	tx.Complete()
	tx.Complete()
	if count != 1 {
		t.Fatalf("observer called %d times, want 1", count)
	}
}

func TestShutdownWithoutInitIsNoop(t *testing.T) {
	Shutdown(context.Background(), 0)
	Shutdown(nil, time.Second)
}

func TestAddDataAndLogAddToTransaction(t *testing.T) {
	last := observe(t)
	tx, ctx := NewTransactionWithCtx(context.Background(), "URL", "GET /x")
	AddData(ctx, "line-1")
	tx.AddData("k", "v")
	tx.SetStatus(SUCCESS)
	tx.Complete()

	tr := last()
	if tr.data["log"] != "line-1" || tr.data["k"] != "v" {
		t.Fatalf("data = %+v", tr.data)
	}
	if tr.status != SUCCESS {
		t.Fatalf("status = %q, want %q", tr.status, SUCCESS)
	}
}

func TestErrorStatusConstants(t *testing.T) {
	if SUCCESS != "0" {
		t.Fatalf("SUCCESS = %q, want 0", SUCCESS)
	}
	if ERROR != "error" {
		t.Fatalf("ERROR = %q, want error", ERROR)
	}
	_ = errors.New("sanity")
}

func BenchmarkNewTransactionNoop(b *testing.B) {
	ctx := context.Background()
	for i := 0; i < b.N; i++ {
		tx, _ := NewTransactionWithCtx(ctx, "URL", "GET /bench"+strconv.Itoa(i))
		tx.Complete()
	}
}
