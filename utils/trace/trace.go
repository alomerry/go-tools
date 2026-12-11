package trace

import (
	"context"

	"github.com/alomerry/go-tools/components/dog"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/rs/xid"
)

func GetTraceId(ctx context.Context, defaultVal string) string {
	if ctx == nil {
		return defaultVal
	}

	if tid := dog.TraceIdFromCtx(ctx); tid != "" {
		return tid
	}

	return defaultVal
}

func GetOrNewTraceId(ctx context.Context) (string, bool) {
	tid := GetTraceId(ctx, "")
	if len(tid) == 0 {
		return xid.New().String(), false
	}

	return tid, true
}

func GetOrNewTraceCtx(ctx context.Context) (context.Context, string) {
	tid, exists := GetOrNewTraceId(ctx)
	if ctx == nil {
		ctx = context.TODO()
	}

	if !exists {
		return context.WithValue(ctx, cons.TraceIdKey, tid), tid
	}
	return ctx, tid
}

func NewContext(ctx context.Context) context.Context {
	tid, exists := GetOrNewTraceId(ctx)
	if ctx == nil {
		ctx = context.TODO()
	}

	if !exists {
		return context.WithValue(ctx, cons.TraceIdKey, tid)
	}
	return ctx
}
