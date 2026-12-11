// Package dog 是 dog APM SDK 的薄门面：把 github.com/alomerry/dog/sdk 的
// OTel 形态包装成 cat-go 的调用形状（NewTransactionWithCtx / LogEvent /
// LogError / HTTPMiddleware），让存量 cat 调用点只需换 import 与极少改动即可迁移。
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

// transactionTypeHTTP 为 HTTP 事务类型，对齐 cat 的事务类型命名（problem 事件的
// 事件类型另有约定，见 event.go）。
const transactionTypeHTTP = "URL"

// shutdownTimeout 是门面传给 SDK 的 provider flush 上限（ForceFlush + Shutdown）。
// SDK 内部还会先做一轮缓冲补传（自带 10s ctx），因此进程退出的最坏耗时约 15s。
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

// transaction 只是在 SDK 事务上补一个本地 trace id（SDK 的 Transaction 不暴露
// trace id），其余行为全部委托 SDK。
type transaction struct {
	dogsdk.Transaction
	traceId string
}

func (t *transaction) TraceId() string { return t.traceId }

// AddData 按 cat 口径截断单值（日志 hook 会把整行日志塞进 "log" 键）。
func (t *transaction) AddData(k, v string) {
	t.Transaction.AddData(k, truncateString(v, maxDataValue))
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

// Shutdown 刷新并关闭 SDK（优雅退出时挂在 main 的 defer 上），失败只记 Warn，
// 不影响进程退出。最坏耗时约 15s（缓冲补传 10s + provider flush 5s），k8s 默认
// 30s 的 terminationGracePeriodSeconds 内安全；调小 grace 的服务需留意。
func Shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := dogsdk.Shutdown(ctx); err != nil {
		logrus.WithField("err", err).Warn("dog sdk shutdown failed")
	}
}
