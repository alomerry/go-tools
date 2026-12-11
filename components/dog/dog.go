// Package dog 是 dog APM SDK 的薄门面：把 github.com/alomerry/dog/sdk 的
// OTel 形态包装成 cat-go 的调用形状（NewTransactionWithCtx / LogEvent /
// LogError / HTTPMiddleware / UnaryServerInterceptor），让存量 cat 调用点只需
// 换 import 与极少改动即可迁移。
//
// 与 cat 的关键差异（均为刻意设计）：
//   - trace id 来自 OTel span（32 位 hex），不再是 xid；未初始化时仍生成 xid
//     兜底并写入 ctx[cons.TraceIdKey]，保证日志链路不断链。
//   - LogError 不再把父事务置为 ERROR（只记一条 Error 事件），保持「记录错误
//     不改请求状态」的语义；请求状态只由中间件/调用方 SetStatus 决定。
//   - 跨进程传播走 W3C traceparent（见 trace.go），grpc 侧由
//     ContextFromIncomingMetadata / OutgoingGRPCMetadata 负责收发。
package dog

import (
	"context"
	"sync/atomic"
	"time"

	dogsdk "github.com/alomerry/dog/sdk"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/rs/xid"
	"github.com/sirupsen/logrus"
)

// 事务状态常量，与 dog SDK 口径对齐：SUCCESS（"0"）与空串视为成功，其余为错误。
const (
	SUCCESS = dogsdk.StatusSuccess
	ERROR   = "error"
)

// 事务类型，对齐 cat 的事务类型命名（problem 事件的事件类型另有约定，见 event.go）。
const (
	transactionTypeHTTP = "URL"
	transactionTypeRPC  = "RPC"
)

// shutdownTimeout 为调用方未给有效超时时的兜底退出等待时间。
const shutdownTimeout = 5 * time.Second

// Transactor 表示一个 dog 风格的事务（调用段打点），形状与 cat.Transactor 一致。
type Transactor interface {
	// Complete 结束事务并上报 span，重复调用只计一次。
	Complete()
	// SetStatus 设置事务状态（SUCCESS / ERROR 或自定义字符串）。
	SetStatus(status string)
	// AddData 附加键值对，作为 span 属性落库。
	AddData(k, v string)
	// TraceId 返回事务的 trace id（32 位 hex 或未初始化时的 xid 兜底）。
	TraceId() string
}

// txnObserver 仅供包内测试断言事务生命周期与状态，生产环境恒为 nil。
var txnObserver func(*transaction)

type transaction struct {
	dogsdk.Transaction
	traceId  string
	status   string
	complete atomic.Bool
	// data 仅在测试观测缝启用时记录（生产恒为 nil，零额外分配）。
	data map[string]string
}

func (t *transaction) TraceId() string { return t.traceId }

func (t *transaction) AddData(k, v string) {
	t.Transaction.AddData(k, v)
	if txnObserver != nil {
		if t.data == nil {
			t.data = make(map[string]string, 2)
		}
		t.data[k] = v
	}
}

func (t *transaction) SetStatus(status string) {
	t.status = status
	t.Transaction.SetStatus(status)
}

// Complete 自身保证只观测/上报一次（SDK 内部同样幂等，这里是为了 observer 不被重复调用）。
func (t *transaction) Complete() {
	if !t.complete.CompareAndSwap(false, true) {
		return
	}
	t.Transaction.Complete()
	if txnObserver != nil {
		txnObserver(t)
	}
}

// ctxKeyTransaction 私有 ctx key，避免与其他组件的 string key 冲突。
type ctxKeyTransaction struct{}

// NewTransactionWithCtx 创建事务并返回携带事务的 ctx（同时把 trace id 注入
// cons.TraceIdKey，供日志组件与下游中间件提取）。
//
// trace id 优先级：当前 OTel span（含 incoming traceparent 建立的远程父 span）>
// ctx 已有 cons.TraceIdKey > 新生成 xid。返回顺序与 cat.NewTransactionWithCtx 一致。
func NewTransactionWithCtx(ctx context.Context, ttype, name string) (Transactor, context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	ctx, stx := dogsdk.StartTransaction(ctx, ttype, name)

	tid := spanTraceId(ctx)
	if tid == "" {
		tid = TraceIdFromCtx(ctx)
	}
	if tid == "" {
		tid = xid.New().String()
	}

	nctx := context.WithValue(ctx, cons.TraceIdKey, tid)
	t := &transaction{Transaction: stx, traceId: tid}
	return t, context.WithValue(nctx, ctxKeyTransaction{}, t)
}

// TransactionFromCtx 取出 ctx 中的当前事务；不存在时返回 nil。
func TransactionFromCtx(ctx context.Context) Transactor {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(ctxKeyTransaction{}).(Transactor)
	return t
}

// AddData 向当前事务附加一条数据，固定以 "log" 为键（日志 hook 专用）。
func AddData(ctx context.Context, value string) {
	if t := TransactionFromCtx(ctx); t != nil {
		t.AddData("log", value)
	}
}

// TraceIdFromCtx 返回 ctx 中当前事务的 TraceId；无事务时回落 ctx 上的
// cons.TraceIdKey（日志组件可能拿到只有 trace id、没有事务的 ctx）。都没有返回空串。
func TraceIdFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if t := TransactionFromCtx(ctx); t != nil {
		return t.TraceId()
	}
	id, _ := ctx.Value(cons.TraceIdKey).(string)
	return id
}

// Shutdown 刷新并关闭 SDK（优雅退出时挂在 main 的 defer 上）。timeout<=0 时
// 兜底 shutdownTimeout；失败只记 Warn，不影响进程退出。
func Shutdown(ctx context.Context, timeout time.Duration) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = shutdownTimeout
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := dogsdk.Shutdown(sctx); err != nil {
		logrus.WithField("err", err).Warn("dog sdk shutdown failed")
	}
}
