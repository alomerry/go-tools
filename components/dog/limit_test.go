package dog

import (
	"context"
	"strings"
	"testing"
	"time"

	dogsdk "github.com/alomerry/dog/sdk"
	"go.opentelemetry.io/otel/trace"
)

// fakeTransaction 让事务级截断可在包内断言（生产代码不需要观测缝）。
type fakeTransaction struct {
	data      map[string]string
	status    string
	completed bool
}

func (f *fakeTransaction) AddData(k, v string) {
	if f.data == nil {
		f.data = map[string]string{}
	}
	f.data[k] = v
}

func (f *fakeTransaction) SetStatus(status string)   { f.status = status }
func (f *fakeTransaction) SetDuration(time.Duration) {}
func (f *fakeTransaction) Complete()                 { f.completed = true }

var _ dogsdk.Transaction = (*fakeTransaction)(nil)

func TestTruncateString(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"short", 10, "short"},
		{"abcdef", 3, "abc"},
		{"中文截断", 4, "中"}, // 4 字节落在第二个汉字中间，回退到 rune 边界
		{"中文截断", 3, "中"},
		{"", 3, ""},
		{"abc", 0, ""},
		{"abc", -1, ""},
	}
	for _, c := range cases {
		if got := truncateString(c.in, c.max); got != c.want {
			t.Fatalf("truncateString(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestTransactionAddDataTruncatesValue(t *testing.T) {
	fake := &fakeTransaction{}
	tx := &transaction{Transaction: fake, traceId: "t"}

	tx.AddData("k", strings.Repeat("a", maxDataValue+10))
	if got := len(fake.data["k"]); got != maxDataValue {
		t.Fatalf("AddData value length = %d, want %d", got, maxDataValue)
	}

	// 只有 ctx、没有 span 的日志 hook 路径（AddData(ctx, value)）同样截断
	ctx := context.WithValue(context.Background(), ctxKeyTransaction{}, Transactor(tx))
	AddData(ctx, strings.Repeat("b", maxDataValue+1))
	if got := len(fake.data["log"]); got != maxDataValue {
		t.Fatalf("AddData(ctx) value length = %d, want %d", got, maxDataValue)
	}
	if fake.status != "" || fake.completed {
		t.Fatal("AddData must not change status or complete the transaction")
	}
}

func TestSanitizeTypeTruncatesAndNormalizes(t *testing.T) {
	if got := sanitizeType("line1\nline2"); got != "line1 line2" {
		t.Fatalf("sanitizeType newline = %q, want single line", got)
	}
	if got := len(sanitizeType(strings.Repeat("x", maxProblemType+50))); got != maxProblemType {
		t.Fatalf("sanitizeType length = %d, want %d", got, maxProblemType)
	}
	if got := sanitizeType("  \n "); got != fallbackProblemType {
		t.Fatalf("sanitizeType blank = %q, want %q", got, fallbackProblemType)
	}
}

func TestFakeTransactionSatisfiesSDK(t *testing.T) {
	// 编译期已经用 var _ 断言；这里额外确保 trace 包被使用（SpanContext 零值）。
	if (trace.SpanContext{}).IsValid() {
		t.Fatal("zero span context must be invalid")
	}
}
