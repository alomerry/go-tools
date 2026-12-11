package dog

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	dogsdk "github.com/alomerry/dog/sdk"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recordingCtx 用独立 TracerProvider 造一个 recording span，让门面的事件写入
// 可被断言（不依赖 dog server / 全局 SDK 初始化）。
func recordingCtx(t *testing.T) (context.Context, *tracetest.SpanRecorder, trace.Span) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	ctx, span := tp.Tracer("dog-test").Start(context.Background(), "root")
	return ctx, rec, span
}

func attrMap(kvs []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		out[string(kv.Key)] = kv.Value.Emit()
	}
	return out
}

func TestLogEventMapsArgsToKVs(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogEvent(ctx, "Cache", "reload", "size", "1024", "trailing")
	span.End()

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	events := spans[0].Events()
	if len(events) != 1 || events[0].Name != "reload" {
		t.Fatalf("events = %+v, want single reload event", events)
	}
	attrs := attrMap(events[0].Attributes)
	if attrs[dogsdk.AttrEventType] != "Cache" {
		t.Fatalf("event type = %q, want Cache", attrs[dogsdk.AttrEventType])
	}
	if attrs[dogsdk.AttrDataPrefix+"size"] != "1024" {
		t.Fatalf("kv size = %q, want 1024", attrs[dogsdk.AttrDataPrefix+"size"])
	}
	if attrs[dogsdk.AttrDataPrefix+"data"] != "trailing" {
		t.Fatalf("odd arg should map to data key, got %q", attrs[dogsdk.AttrDataPrefix+"data"])
	}
}

func TestLogErrorDoesNotChangeTransactionStatus(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogError(ctx, errors.New("boom"), "host=10.0.0.1")
	span.End()

	sd := rec.Ended()[0]
	if sd.Status().Code != codes.Unset {
		t.Fatalf("span status = %v, want Unset（错误事件不得把事务置为 Error）", sd.Status().Code)
	}
	events := sd.Events()
	// 事件名承载错误类别（errors.New 推导失败退化为 "error"），事件类型固定 Error。
	if len(events) != 1 || events[0].Name != fallbackProblemType {
		t.Fatalf("events = %+v, want single %q event", events, fallbackProblemType)
	}
	attrs := attrMap(events[0].Attributes)
	if attrs[dogsdk.AttrEventType] != "Error" {
		t.Fatalf("event type = %q, want Error", attrs[dogsdk.AttrEventType])
	}
	msg := attrs[dogsdk.AttrDataPrefix+"message"]
	if !strings.Contains(msg, "boom") || !strings.Contains(msg, "host=10.0.0.1") {
		t.Fatalf("message = %q, want boom · host=10.0.0.1", msg)
	}
	if !strings.Contains(msg, problemSeparator) {
		t.Fatalf("message = %q, want separator %q", msg, problemSeparator)
	}
}

func TestLogErrorWithTypeAndNilErr(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogErrorWithType(ctx, "custom\ncategory", nil) // nil error 不产生事件
	LogErrorWithType(ctx, "", errors.New("x"))
	span.End()

	events := rec.Ended()[0].Events()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Name != fallbackProblemType {
		t.Fatalf("event name = %q, want %q", events[0].Name, fallbackProblemType)
	}
}

func TestLogErrorDerivesTypeFromError(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogError(ctx, &fs.PathError{Op: "open", Path: "/x", Err: errors.New("no such file")})
	span.End()

	events := rec.Ended()[0].Events()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Name != "PathError" {
		t.Fatalf("event name = %q, want PathError", events[0].Name)
	}
}

func TestEventKVs(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{nil, nil},
		{[]string{"a", "1"}, []string{"a", "1"}},
		{[]string{"a", "1", "b", "2"}, []string{"a", "1", "b", "2"}},
		{[]string{"a", "1", "tail"}, []string{"a", "1", "data", "tail"}},
		{[]string{"only"}, []string{"data", "only"}},
	}
	for _, c := range cases {
		got := eventKVs(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("eventKVs(%v) = %v, want %v", c.in, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("eventKVs(%v) = %v, want %v", c.in, got, c.want)
			}
		}
	}
}

func TestLogEventNilCtxIsSafe(t *testing.T) {
	LogEvent(nil, "E", "n") //nolint:staticcheck // 显式验证 nil ctx 不 panic
	LogError(nil, errors.New("x"))
}
