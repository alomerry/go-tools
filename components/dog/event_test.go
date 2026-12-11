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

func TestLogEventJoinsArgsIntoData(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogEvent(ctx, "Cache", "reload", "size", "1024")
	LogEvent(ctx, "Cache", "empty")
	span.End()

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	events := spans[0].Events()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}

	first := attrMap(events[0].Attributes)
	if first[dogsdk.AttrEventType] != "Cache" {
		t.Fatalf("event type = %q, want Cache", first[dogsdk.AttrEventType])
	}
	if got := first[dogsdk.AttrDataPrefix+"data"]; got != "size\n1024" {
		t.Fatalf("joined data = %q, want size\\n1024", got)
	}
	if events[0].Name != "reload" {
		t.Fatalf("event name = %q, want reload", events[0].Name)
	}

	second := attrMap(events[1].Attributes)
	if got, ok := second[dogsdk.AttrDataPrefix+"data"]; !ok || got != "" {
		t.Fatalf("no-arg event data = %q (present=%v), want empty data key", got, ok)
	}
}

func TestLogEventTruncatesData(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogEvent(ctx, "Cache", "big", strings.Repeat("x", maxEventData+100))
	span.End()

	attrs := attrMap(rec.Ended()[0].Events()[0].Attributes)
	if got := len(attrs[dogsdk.AttrDataPrefix+"data"]); got != maxEventData {
		t.Fatalf("event data length = %d, want %d", got, maxEventData)
	}
}

func TestLogErrorTruncatesMessage(t *testing.T) {
	ctx, rec, span := recordingCtx(t)
	LogError(ctx, errors.New(strings.Repeat("y", maxProblemMessage+100)))
	span.End()

	attrs := attrMap(rec.Ended()[0].Events()[0].Attributes)
	if got := len(attrs[dogsdk.AttrDataPrefix+"message"]); got != maxProblemMessage {
		t.Fatalf("problem message length = %d, want %d", got, maxProblemMessage)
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

func TestLogEventNilCtxIsSafe(t *testing.T) {
	LogEvent(nil, "E", "n") //nolint:staticcheck // 显式验证 nil ctx 不 panic
	LogError(nil, errors.New("x"))
}
