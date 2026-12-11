package dog

import (
	"context"
	"crypto/rand"
	"strings"

	"github.com/alomerry/go-tools/static/cons"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// traceparentHeader / tracestateHeader 为 W3C Trace Context 的传播头名
// （HTTP header 与 gRPC metadata key 同形，均小写）。
const (
	traceparentHeader = "traceparent"
	tracestateHeader  = "tracestate"
)

// IsTraceId 判断 s 是否为合法的 32 位小写 hex trace id（全 0 非法）。
func IsTraceId(s string) bool {
	if len(s) != 32 {
		return false
	}
	if strings.ToLower(s) != s {
		return false
	}
	id, err := trace.TraceIDFromHex(s)
	if err != nil {
		return false
	}
	return id.IsValid()
}

// spanTraceId 返回 ctx 当前 span 的 trace id；无有效 span 时返回空串。
func spanTraceId(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return sc.TraceID().String()
	}
	return ""
}

// TraceparentFromCtx 生成 W3C traceparent（00-<traceid>-<spanid>-<flags>），
// 用于出站传播。ctx 无有效 span 但带 32 位 hex trace id（SDK 未初始化/仅有
// 上游注入的 x-trace-id）时合成一个随机 span id，保证 trace 链路不断。
// 两者都没有时返回空串（不注入伪造头）。
func TraceparentFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return encodeTraceparent(sc)
	}
	tid := TraceIdFromCtx(ctx)
	if !IsTraceId(tid) {
		return ""
	}
	id, err := trace.TraceIDFromHex(tid)
	if err != nil {
		return ""
	}
	return encodeTraceparent(trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    id,
		SpanID:     randomSpanId(),
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	}))
}

// encodeTraceparent 用 OTel W3C propagator 序列化 span context（ctx 里挂的只是
// 远程只读 span，Inject 不会新建 span）。
func encodeTraceparent(sc trace.SpanContext) string {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(trace.ContextWithRemoteSpanContext(context.Background(), sc), carrier)
	return carrier.Get(traceparentHeader)
}

// TraceStateFromCtx 返回当前 span 的 tracestate 串；没有则空串。供出站 gRPC
// metadata 与网关 HTTP 头注入（dog 中间件）成对传播 traceparent/tracestate。
func TraceStateFromCtx(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceState().String()
}

// ContextWithTraceId 把合法的 32 位 hex trace id 作为远程父 span 挂到 ctx 上
// （span id 随机，标记 sampled），使后续 NewTransactionWithCtx 继续同一条
// trace。入参非法时原样返回 ctx。
func ContextWithTraceId(ctx context.Context, traceId string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	traceId = strings.ToLower(strings.TrimSpace(traceId))
	if !IsTraceId(traceId) {
		return ctx
	}
	id, err := trace.TraceIDFromHex(traceId)
	if err != nil {
		return ctx
	}
	nctx := trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    id,
		SpanID:     randomSpanId(),
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	}))
	return context.WithValue(nctx, cons.TraceIdKey, traceId)
}

// contextWithTraceparentState 用 OTel W3C propagator 解析 traceparent（+可选
// tracestate），把远程父 span 挂到 ctx 并把 trace id 写入 cons.TraceIdKey。
// traceparent 缺失或非法时原样返回 ctx。
func contextWithTraceparentState(ctx context.Context, traceparent, tracestate string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if traceparent == "" {
		return ctx
	}
	carrier := propagation.MapCarrier{traceparentHeader: traceparent}
	if tracestate != "" {
		carrier.Set(tracestateHeader, tracestate)
	}
	nctx := propagation.TraceContext{}.Extract(ctx, carrier)
	sc := trace.SpanContextFromContext(nctx)
	if !sc.IsValid() {
		return ctx
	}
	return context.WithValue(nctx, cons.TraceIdKey, sc.TraceID().String())
}

// randomSpanId 生成随机 span id（全 0 概率 2^-64，不值得为此加分支）。
func randomSpanId() trace.SpanID {
	var id trace.SpanID
	_, _ = rand.Read(id[:])
	return id
}
