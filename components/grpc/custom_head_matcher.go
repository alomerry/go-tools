package grpc

import (
	"github.com/alomerry/go-tools/static/cons"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
)

// https://grpc-ecosystem.github.io/grpc-gateway/docs/tutorials/introduction/

func CustomMatcher(key string) (string, bool) {
	switch key {
	case cons.TraceIdKey,
		// W3C Trace Context：dog 门面跨进程传播 traceparent，需透传进 gRPC metadata。
		"traceparent",
		"tracestate":
		return key, true
	default:
		return runtime.DefaultHeaderMatcher(key)
	}
}
