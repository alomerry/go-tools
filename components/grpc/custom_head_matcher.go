package grpc

import (
	"net/textproto"
	"strings"

	"github.com/alomerry/go-tools/static/cons"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
)

// https://grpc-ecosystem.github.io/grpc-gateway/docs/tutorials/introduction/

// CustomMatcher 把网关请求头映射为 gRPC metadata key（grpc-gateway
// WithIncomingHeaderMatcher）。grpc-gateway 在调用 matcher 之前会先把 header key
// canonical 化（textproto.CanonicalMIMEHeaderKey），所以这里必须按「canonical 后
// 小写」比较，否则 "Traceparent" != "traceparent" 会被丢弃。返回 key 必须是
// 小写（gRPC metadata 要求）。
func CustomMatcher(key string) (string, bool) {
	switch k := strings.ToLower(textproto.CanonicalMIMEHeaderKey(key)); k {
	case cons.TraceIdKey,
		// W3C Trace Context：dog 门面跨进程传播 traceparent/tracestate，需透传进
		// gRPC metadata。
		"traceparent",
		"tracestate":
		return k, true
	default:
		return runtime.DefaultHeaderMatcher(key)
	}
}
