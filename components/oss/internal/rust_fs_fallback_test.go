package internal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rust-fs 数据面兜底单测：httptest 桩模拟主端/兜底端 S3 行为——
//   - 主端连接拒绝（httptest Server 先起后关）→ 兜底端成功，数据面操作应经
//     兜底端完成
//   - 主端业务错误（403）→ 不得兜底（兜底端零命中），错误原样透出
//   - body 不可重放（非 seekable）→ 不兜底，避免半程上传静默截断
//   - 无兜底端配置 → 行为与无兜底完全一致

// closedServer 返回一个已关闭服务的 URL（端口不再监听 → 连接拒绝）。
func closedServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NewServeMux())
	url := srv.URL
	srv.Close()
	return url
}

// countingServer 起一个兜底端桩，命中数经 hits 观测；handler 自定义响应。
func countingServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *int64) {
	t.Helper()
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func getObjectHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-fallback"`)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}
}

func putObjectHandler(received *[]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*received = body
		w.Header().Set("ETag", `"etag-put"`)
		w.WriteHeader(http.StatusOK)
	}
}

func newFallbackTestRustFs(t *testing.T, primaryURL string, fallback *httptest.Server) *RustFs {
	t.Helper()
	rust, err := newRustFs(primaryURL, fallback.URL, "ak", "sk")
	require.NoError(t, err)
	return rust
}

func TestRustFsFallback_GetObject_PrimaryDown(t *testing.T) {
	primary := closedServer(t)
	fallback, hits := countingServer(t, getObjectHandler("hello-fallback"))

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	rc, err := client.GetObject(context.TODO(), "hello.txt")
	require.NoError(t, err)
	defer rc.Close()
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, "hello-fallback", string(data))
	assert.Equal(t, int64(1), atomic.LoadInt64(hits), "兜底端应恰好被命中一次")
}

func TestRustFsFallback_PutObject_PrimaryDown_ReplaySeekableBody(t *testing.T) {
	primary := closedServer(t)
	var received []byte
	fallback, hits := countingServer(t, putObjectHandler(&received))

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	payload := []byte("upload-payload")
	err := client.PutObject(context.TODO(), "upload.bin", bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
	assert.Equal(t, payload, received, "兜底端应收到完整 body（回卷后重传）")
}

func TestRustFsFallback_PutObject_PrimaryDown_NonSeekableNoFallback(t *testing.T) {
	primary := closedServer(t)
	var received []byte
	fallback, hits := countingServer(t, putObjectHandler(&received))

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	// 非 seekable body 无法安全重放（半程读取后重传会截断），不参与兜底。
	payload := []byte("upload-payload")
	reader := struct{ io.Reader }{bytes.NewReader(payload)}
	err := client.PutObject(context.TODO(), "upload.bin", reader, int64(len(payload)))
	assert.Error(t, err)
	assert.Empty(t, received)
	assert.Equal(t, int64(0), atomic.LoadInt64(hits), "不可重放 body 不得兜底")
}

func TestRustFsFallback_PrimaryDown_FallbackDown(t *testing.T) {
	// 兜底端也失败：返回兜底端错误（更有可读性），不吞错不假成功。
	primary := closedServer(t)
	fallback, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
	})

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	_, err := client.GetObject(context.TODO(), "hello.txt")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "StatusCode: 403", "应返回兜底端错误")
	assert.Equal(t, int64(1), atomic.LoadInt64(hits), "兜底端应被尝试一次")
}

func TestRustFsFallback_UploadFromLocal_PrimaryDown(t *testing.T) {
	primary := closedServer(t)
	var received []byte
	fallback, hits := countingServer(t, putObjectHandler(&received))

	rust := newFallbackTestRustFs(t, primary, fallback)
	// UploadFromLocal 不在 meta.OSSClient 契约上，需断言为具体类型；
	// Bucket 绑定同样透传兜底客户端。
	bound, ok := rust.Bucket(context.TODO(), "blog").(*RustFs)
	require.True(t, ok)

	filePath := filepath.Join(t.TempDir(), "upload.bin")
	require.NoError(t, os.WriteFile(filePath, []byte("file-payload"), 0o644))

	_, err := bound.UploadFromLocal(context.TODO(), filePath, "upload.bin")
	require.NoError(t, err)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
	assert.Equal(t, []byte("file-payload"), received, "兜底端应收到完整文件内容")
}

// errSeeker 每次 Seek 都失败的 reader：验证位置捕获失败→放弃兜底仅主端执行
// （P1 语义：body 状态不确定时宁失败也不发不完整数据）。
type errSeeker struct{ io.Reader }

func (errSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("seek failed") }

func TestRustFsFallback_PutObject_SeekCaptureFailure_NoFallback(t *testing.T) {
	primary := closedServer(t)
	var received []byte
	fallback, hits := countingServer(t, putObjectHandler(&received))

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	payload := []byte("upload-payload")
	err := client.PutObject(context.TODO(), "upload.bin", errSeeker{bytes.NewReader(payload)}, int64(len(payload)))
	assert.Error(t, err)
	assert.Empty(t, received)
	assert.Equal(t, int64(0), atomic.LoadInt64(hits), "Seek 捕获失败应放弃兜底")
}

// TestWithFallback_BeforeRetryError_SkipFallback 钉死 P1 的 withFallback
// 侧语义：beforeRetry（重放准备）失败→放弃兜底返回主端错误，兜底端零命中。
func TestWithFallback_BeforeRetryError_SkipFallback(t *testing.T) {
	primary := closedServer(t)
	fallback, hits := countingServer(t, getObjectHandler("should-not-be-served"))
	rust := newFallbackTestRustFs(t, primary, fallback)

	primaryErr := &url.Error{Op: "Post", URL: primary,
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}}
	_, err := withFallback(rust, func(_ *s3.Client) (string, error) {
		return "", primaryErr
	}, func() error {
		return errors.New("rewind failed")
	})
	assert.ErrorIs(t, err, primaryErr, "应返回主端错误而非兜底错误")
	assert.Equal(t, int64(0), atomic.LoadInt64(hits), "beforeRetry 失败不得触达兜底端")
}

func TestRustFsFallback_BusinessError_NoFallback(t *testing.T) {
	// 主端 403（签名类业务错误）：不得兜底，错误原样透出。
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
	}))
	t.Cleanup(primarySrv.Close)
	fallback, hits := countingServer(t, getObjectHandler("should-not-be-served"))

	rust := newFallbackTestRustFs(t, primarySrv.URL, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	_, err := client.GetObject(context.TODO(), "hello.txt")
	assert.Error(t, err)
	assert.Equal(t, int64(0), atomic.LoadInt64(hits), "业务错误不得触发兜底")
}

func TestRustFsFallback_PrimaryHealthy_NoFallback(t *testing.T) {
	primarySrv, primaryHits := countingServer(t, getObjectHandler("hello-primary"))
	fallback, fallbackHits := countingServer(t, getObjectHandler("hello-fallback"))

	rust := newFallbackTestRustFs(t, primarySrv.URL, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	rc, err := client.GetObject(context.TODO(), "hello.txt")
	require.NoError(t, err)
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	assert.Equal(t, "hello-primary", string(data))
	assert.Equal(t, int64(1), atomic.LoadInt64(primaryHits))
	assert.Equal(t, int64(0), atomic.LoadInt64(fallbackHits), "主端健康时不得触碰兜底端")
}

func TestRustFsFallback_ListObjectsPage_PrimaryDown(t *testing.T) {
	primary := closedServer(t)
	const listXML = `<?xml version="1.0" encoding="UTF-8"?>` +
		`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
		`<Name>blog</Name><IsTruncated>false</IsTruncated>` +
		`<Contents><Key>hello.txt</Key><Size>14</Size></Contents>` +
		`</ListBucketResult>`
	fallback, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, listXML)
	})

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	page, err := client.ListObjectsPage(context.TODO(), "blog", "", "", false, 10)
	require.NoError(t, err)
	require.Len(t, page.Objects, 1)
	assert.Equal(t, "hello.txt", page.Objects[0].Key)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
}

func TestRustFsFallback_NoFallbackConfig_PrimaryOnly(t *testing.T) {
	// 未配置兜底端（fallbackEndpoint 为空）：行为与无兜底完全一致，主端错误透出。
	primary := closedServer(t)

	rust, err := newRustFs(primary, "", "ak", "sk")
	require.NoError(t, err)
	assert.Nil(t, rust.fallback, "未配置兜底端时不应构造兜底客户端")

	_, err = rust.Bucket(context.TODO(), "blog").GetObject(context.TODO(), "hello.txt")
	assert.Error(t, err)
}

func TestIsNetworkError(t *testing.T) {
	newURLError := func(err error) *url.Error {
		return &url.Error{Op: "Post", URL: "http://127.0.0.1:1/blog/hello.txt", Err: err}
	}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"connection refused", newURLError(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}), true},
		{"dns failure", newURLError(&net.DNSError{Err: "no such host", Name: "rustfs.internal"}), true},
		{"tls handshake failure", newURLError(errors.New("tls: handshake failure")), true},
		{"io timeout (transport level)", newURLError(&net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("i/o timeout")}), true},
		{"sdk retries exhausted wrapping transport error", fmt.Errorf("exceeded maximum number of attempts, 3, %w", newURLError(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")})), true},
		{"http 403 response error", &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusForbidden}}, Err: errors.New("api error AccessDenied")}, false},
		{"operation error wrapping api error", fmt.Errorf("operation error S3: GetObject, https response error StatusCode: 403, api error AccessDenied"), false},
		{"api 5xx server error", &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusBadGateway}}, Err: errors.New("api error InternalError")}, false},
		{"context canceled", fmt.Errorf("send failed: %w", context.Canceled), false},
		{"context deadline exceeded", fmt.Errorf("exceeded maximum number of attempts, 3, %w", context.DeadlineExceeded), false},
		{"plain error", errors.New("serialization failed"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isNetworkError(tt.err))
		})
	}
}
