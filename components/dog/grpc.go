package dog

import (
	"context"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

// ContextFromIncomingMetadata 从 incoming gRPC metadata 提取 traceparent /
// tracestate，建立远程父 span 并写入 cons.TraceIdKey。
//
// ctx 已有有效 span（例如 access log 拦截器已先行建事务）时直接返回原 ctx，
// 保证调用顺序无关且不会把子 span 的父关系打断。
func ContextFromIncomingMetadata(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	return contextWithTraceparentState(ctx,
		firstMD(md, traceparentHeader),
		firstMD(md, tracestateHeader),
	)
}

// OutgoingGRPCMetadata 返回携带 W3C trace context 的 outgoing metadata，
// 供 client interceptor 统一注入（所有服务间 gRPC 调用共用）。
// 无有效 trace id 时返回 nil（不注入伪造头）。
func OutgoingGRPCMetadata(ctx context.Context) metadata.MD {
	tp := TraceparentFromCtx(ctx)
	if tp == "" {
		return nil
	}
	md := metadata.Pairs(traceparentHeader, tp)
	if ts := TraceStateFromCtx(ctx); ts != "" {
		md.Set(tracestateHeader, ts)
	}
	return md
}

func firstMD(md metadata.MD, key string) string {
	vals := md.Get(key)
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}
