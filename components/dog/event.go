package dog

import (
	"context"
	"errors"
	"reflect"
	"strings"

	dogsdk "github.com/alomerry/dog/sdk"
)

// 事件类型常量：错误事件统一记为 "Error"（dog server 报错大盘按事件类型过滤）。
const (
	errorEventType = "Error"
)

// problemSeparator 为错误消息内各段的连接符，与 cat 上报侧共用口径。
const problemSeparator = " · "

// fallbackProblemType 为错误类别推导失败时的兜底值，保证事件仍可按类型过滤。
const fallbackProblemType = "error"

// LogEvent 记录一条事件（span event / 无事务时独立 span）。
// args 为可变段：偶数个按 k=v 成对解释，奇数个时最后一段用 "data" 键承载
// （对齐 cat.LogEvent 的「多余内容并入 data」习惯）。
func LogEvent(ctx context.Context, mtype, name string, args ...string) {
	dogsdk.LogEvent(contextOrBackground(ctx), mtype, name, eventKVs(args)...)
}

// LogError 记录一条错误事件，type 为从 err 推导的错误类别。
//
// 注意：这里刻意不调用 dogsdk.LogError —— 那会把父事务置为 ERROR。dog 门面保持
// cat 的「记录错误不改请求状态」语义：请求是否失败只由调用方/中间件 SetStatus 决定。
func LogError(ctx context.Context, err error, args ...string) {
	LogErrorWithType(ctx, errorCategory(err), err, args...)
}

// LogErrorWithType 与 LogError 的差异仅在事件名（type tag）来源：typ 由调用方
// 显式指定（logrus hook 场景没有原始 error 值）。err 为 nil 时空操作。
func LogErrorWithType(ctx context.Context, typ string, err error, args ...string) {
	if err == nil {
		return
	}
	typ = sanitizeType(typ)
	dogsdk.LogEvent(contextOrBackground(ctx), errorEventType, typ,
		"message", joinMessage(err.Error(), args...))
}

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// eventKVs 把 cat 风格的字符串可变段转成 SDK 需要的成对 kvs。
func eventKVs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	kvs := make([]string, 0, len(args)+1)
	for i := 0; i+1 < len(args); i += 2 {
		kvs = append(kvs, args[i], args[i+1])
	}
	if len(args)%2 == 1 {
		kvs = append(kvs, "data", args[len(args)-1])
	}
	return kvs
}

// sanitizeType 单行化 + 兜底：事件名会作为 dog 的事件类型/名称维度，换行会污染
// 聚合视图；空值退化为 fallbackProblemType。
func sanitizeType(typ string) string {
	typ = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, typ)
	if strings.TrimSpace(typ) == "" {
		return fallbackProblemType
	}
	return typ
}

// joinMessage 以 problemSeparator 连接非空段。
func joinMessage(first string, rest ...string) string {
	parts := make([]string, 0, len(rest)+1)
	for _, p := range append([]string{first}, rest...) {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, problemSeparator)
}

// errorCategory 沿 Unwrap 链取具体错误类型名（如 *fs.PathError → PathError），
// 与 cat.errorCategory 同口径；链路只有 errors/fmt 通用包装时返回空串由
// sanitizeType 兜底。
func errorCategory(err error) string {
	for err != nil {
		t := reflect.TypeOf(err)
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if pkg := t.PkgPath(); pkg != "errors" && pkg != "fmt" {
			if name := t.Name(); name != "" {
				return name
			}
		}
		err = errors.Unwrap(err)
	}
	return ""
}
