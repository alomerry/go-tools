package dog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/alomerry/go-tools/static/cons"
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
		return formatTraceparent(sc)
	}
	tid := TraceIdFromCtx(ctx)
	if !IsTraceId(tid) {
		return ""
	}
	id, err := trace.TraceIDFromHex(tid)
	if err != nil {
		return ""
	}
	return formatTraceparent(trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    id,
		SpanID:     randomSpanId(),
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	}))
}

// TraceStateFromCtx 返回当前 span 的 tracestate 串；没有则空串。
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
	return contextWithRemoteSpan(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    id,
		SpanID:     randomSpanId(),
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	}))
}

// ContextWithTraceparent 解析 W3C traceparent（version 00），把远程父 span 挂到
// ctx 上并把 trace id 写入 cons.TraceIdKey。解析失败时原样返回 ctx。
func ContextWithTraceparent(ctx context.Context, traceparent string) context.Context {
	return contextWithTraceparentState(ctx, traceparent, "")
}

func contextWithTraceparentState(ctx context.Context, traceparent, tracestate string) context.Context {
	sc, ok := parseTraceparent(traceparent)
	if !ok {
		return ctx
	}
	if ts, err := trace.ParseTraceState(tracestate); err == nil && ts.Len() > 0 {
		sc = trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    sc.TraceID(),
			SpanID:     sc.SpanID(),
			TraceFlags: sc.TraceFlags(),
			TraceState: ts,
			Remote:     true,
		})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return contextWithRemoteSpan(ctx, sc)
}

// contextWithRemoteSpan 落 ctx：OTel 远程父 span + cons.TraceIdKey（日志链路）。
func contextWithRemoteSpan(ctx context.Context, sc trace.SpanContext) context.Context {
	nctx := trace.ContextWithRemoteSpanContext(ctx, sc)
	return context.WithValue(nctx, cons.TraceIdKey, sc.TraceID().String())
}

// parseTraceparent 解析 "00-<32hex>-<16hex>-<2hex>"；不校验 version 的语义演进，
// 仅接受 4 段且版本/长度/取值合法的形态。
func parseTraceparent(traceparent string) (trace.SpanContext, bool) {
	parts := strings.Split(traceparent, "-")
	if len(parts) != 4 {
		return trace.SpanContext{}, false
	}
	if len(parts[0]) != 2 || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return trace.SpanContext{}, false
	}
	if _, err := hex.DecodeString(parts[0]); err != nil {
		return trace.SpanContext{}, false
	}
	tid, err := trace.TraceIDFromHex(strings.ToLower(parts[1]))
	if err != nil || !tid.IsValid() {
		return trace.SpanContext{}, false
	}
	sid, err := trace.SpanIDFromHex(strings.ToLower(parts[2]))
	if err != nil || !sid.IsValid() {
		return trace.SpanContext{}, false
	}
	flags, err := hex.DecodeString(parts[3])
	if err != nil || len(flags) != 1 {
		return trace.SpanContext{}, false
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.TraceFlags(flags[0]),
		Remote:     true,
	}), true
}

func formatTraceparent(sc trace.SpanContext) string {
	return "00-" + sc.TraceID().String() + "-" + sc.SpanID().String() + "-" + byteHex(byte(sc.TraceFlags()))
}

func byteHex(b byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[b>>4], digits[b&0x0f]})
}

// randomSpanId 生成合法（非全 0）的随机 span id。
func randomSpanId() trace.SpanID {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 熵源不可用属极端情况：退化为非 0 常量，保证 traceparent 结构合法
		// （该 id 仅用于出站传播的父引用，不参与本地匹配）。
		return trace.SpanID{1}
	}
	id := trace.SpanID(b)
	if !id.IsValid() {
		id = trace.SpanID{1}
	}
	return id
}
