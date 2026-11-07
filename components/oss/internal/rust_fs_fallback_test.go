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

func TestRustFsFallback_StatObject_PrimaryDown(t *testing.T) {
	primary := closedServer(t)
	fallback, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "42")
		w.Header().Set("ETag", `"etag-head"`)
		w.WriteHeader(http.StatusOK)
	})

	rust := newFallbackTestRustFs(t, primary, fallback)
	client := rust.Bucket(context.TODO(), "blog")

	info, err := client.StatObject(context.TODO(), "meta.bin")
	require.NoError(t, err)
	assert.Equal(t, "meta.bin", info.Key)
	assert.Equal(t, int64(42), info.Size)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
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

// 编译期防退化：withFallback 的泛型包装须继续服务于 *s3.Client 调用形态。
var _ func(*RustFs, func(*s3.Client) (any, error), ...func()) (any, error) = withFallback[any]
