package internal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alomerry/go-tools/static/cons"
	"github.com/alomerry/go-tools/static/env"
	"github.com/alomerry/go-tools/test"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewCloudflareR2_DownloadToFileByCloudflareR2(t *testing.T) {
	if !test.IntegrationEnabled() {
		t.Skip("integration test; set GO_TOOLS_TEST_INTEGRATION=1 to enable")
	}
	oss, err := newCloudflareR2(
		env.GetCloudflareAccountId(),
		env.GetCloudflareR2AccountKey(),
		env.GetCloudflareR2AccountSK(),
	)

	assert.Nil(t, err)
	assert.NotNil(t, oss)
	// oss.UploadFromLocal(context.TODO(), cons.OssBucketCdn, "/Users/alomerry/workspace/go-tools/output/avatar.jpg", "blog/666.jpg")
}

func TestCloudflareR2_DownloadToFileByCloudflareR2(t *testing.T) {
	if !test.IntegrationEnabled() {
		t.Skip("integration test; set GO_TOOLS_TEST_INTEGRATION=1 to enable")
	}
	oss, err := newCloudflareR2(
		env.GetCloudflareAccountId(),
		env.GetCloudflareR2AccountKey(),
		env.GetCloudflareR2AccountSK(),
	)

	assert.Nil(t, err)
	assert.NotNil(t, oss)

	ctx := context.TODO()

	filePath, err := oss.Bucket(ctx, cons.OssBucketCdn).DownloadToFile(ctx, "backup/blog/markdowns.tar.gz")
	assert.Nil(t, err)
	assert.Greater(t, len(filePath), 0)
	t.Log(filePath)
}

func TestCloudflareR2_ListBuckets(t *testing.T) {
	if !test.IntegrationEnabled() {
		t.Skip("integration test; set GO_TOOLS_TEST_INTEGRATION=1 to enable")
	}
	oss, err := newCloudflareR2(
		env.GetCloudflareAccountId(),
		env.GetCloudflareR2AccountKey(),
		env.GetCloudflareR2AccountSK(),
	)
	assert.Nil(t, err)
	assert.NotNil(t, oss)

	buckets, err := oss.ListBuckets(context.TODO())
	assert.Nil(t, err)
	assert.NotNil(t, buckets)
	for _, bucket := range buckets {
		t.Logf("Bucket %s created at %s", bucket.Name, bucket.CreationDate)
	}
}

// --- R2 Put/Remove/StatObject 单测：httptest 桩（复用 rust_fs_fallback_test.go
// 的 countingServer 命中计数 + rust_fs.go 的 newS3Client 构造 path-style 测试
// 客户端注入 CloudflareR2.client；生产 newCloudflareR2 为虚拟主机寻址、
// endpoint 固定 cloudflare 域，故桩测只钉方法/路径/映射/错误语义，不钉寻址
// 风格；签名不校验）。 ---

func newStubR2(t *testing.T, handler http.HandlerFunc) (*CloudflareR2, *int64) {
	t.Helper()
	srv, hits := countingServer(t, handler)
	cli, err := newS3Client(srv.URL, "ak", "sk")
	require.NoError(t, err)
	r2 := &CloudflareR2{client: cli}
	bound, ok := r2.Bucket(context.Background(), "blog").(*CloudflareR2)
	require.True(t, ok)
	return bound, hits
}

type capturedRequest struct {
	method        string
	path          string
	query         string
	body          []byte
	contentType   string
	contentLength int64
}

func captureHandler(cap *capturedRequest, status int, headers map[string]string, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cap.method = r.Method
		cap.path = r.URL.Path
		cap.query = r.URL.RawQuery
		cap.body = b
		cap.contentType = r.Header.Get("Content-Type")
		cap.contentLength = r.ContentLength
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		if body != "" {
			_, _ = io.WriteString(w, body)
		}
	}
}

func TestCloudflareR2_PutObject(t *testing.T) {
	var cap capturedRequest
	r2, hits := newStubR2(t, captureHandler(&cap, http.StatusOK, map[string]string{"ETag": `"etag-put"`}, ""))

	payload := []byte("upload-payload")
	err := r2.PutObject(context.Background(), "dir/pic.png", bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, cap.method)
	assert.Equal(t, "/blog/dir/pic.png", cap.path)
	assert.Equal(t, payload, cap.body)
	assert.Equal(t, "image/png", cap.contentType, "ContentType 应按扩展名推断（contentTypeByObjectKey 同口径）")
	assert.Equal(t, int64(len(payload)), cap.contentLength, "objectSize>0 应透传 ContentLength")
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
}

func TestCloudflareR2_PutObject_SizeUnknown_BodyStillSent(t *testing.T) {
	var cap capturedRequest
	r2, _ := newStubR2(t, captureHandler(&cap, http.StatusOK, map[string]string{"ETag": `"etag-put"`}, ""))

	payload := []byte("stream-payload")
	err := r2.PutObject(context.Background(), "dir/blob.bin", bytes.NewReader(payload), 0)
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, cap.method)
	assert.Equal(t, payload, cap.body, "objectSize=0（未知）时 body 仍须完整发送")
}

func TestCloudflareR2_PutObject_ErrorPassthrough(t *testing.T) {
	r2, _ := newStubR2(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`)
	})

	err := r2.PutObject(context.Background(), "dir/pic.png", bytes.NewReader([]byte("x")), 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AccessDenied", "上游错误必须原样上抛不吞")
}

func TestCloudflareR2_RemoveObject(t *testing.T) {
	var cap capturedRequest
	r2, hits := newStubR2(t, captureHandler(&cap, http.StatusNoContent, nil, ""))

	err := r2.RemoveObject(context.Background(), "dir/pic.png")
	require.NoError(t, err)
	assert.Equal(t, http.MethodDelete, cap.method)
	assert.Equal(t, "/blog/dir/pic.png", cap.path)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
}

func TestCloudflareR2_StatObject(t *testing.T) {
	var cap capturedRequest
	lastModified := time.Date(2006, 1, 2, 15, 4, 5, 0, time.UTC)
	r2, hits := newStubR2(t, captureHandler(&cap, http.StatusOK, map[string]string{
		"Content-Length": "123",
		"Content-Type":   "image/png",
		"ETag":           `"etag-stat"`,
		"Last-Modified":  lastModified.Format(http.TimeFormat),
	}, ""))

	info, err := r2.StatObject(context.Background(), "dir/pic.png")
	require.NoError(t, err)
	assert.Equal(t, http.MethodHead, cap.method)
	assert.Equal(t, "/blog/dir/pic.png", cap.path)
	assert.Equal(t, "dir/pic.png", info.Key)
	assert.Equal(t, int64(123), info.Size)
	assert.Equal(t, "image/png", info.ContentType)
	assert.Equal(t, `"etag-stat"`, info.ETag)
	assert.True(t, lastModified.Equal(info.LastModified), "LastModified got %v want %v", info.LastModified, lastModified)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
}

func TestCloudflareR2_StatObject_NotFound(t *testing.T) {
	// HEAD 404：AWS SDK 合成 types.NotFound（与 rust_fs StatObject 同口径，
	// 错误原样透出，meta 无哨兵，调用方以 errors.As(*types.NotFound) 或
	// isNotFoundCode(err, "NotFound") 判定）。
	r2, _ := newStubR2(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	_, err := r2.StatObject(context.Background(), "missing.png")
	require.Error(t, err)
	var notFound *types.NotFound
	assert.True(t, errors.As(err, &notFound), "HEAD 404 应为 *types.NotFound，got %T: %v", err, err)
	assert.True(t, isNotFoundCode(err, "NotFound"))
}

// TestCloudflareR2_EmptyKeyGuard 三方法空 objectKey 前置拒绝且不发请求
// （rust_fs 无此守卫，R2 按库维护口径补齐，见 r2.go 方法头注）。
func TestCloudflareR2_EmptyKeyGuard(t *testing.T) {
	r2, hits := newStubR2(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	ctx := context.Background()

	err := r2.PutObject(ctx, "", bytes.NewReader([]byte("x")), 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "objectKey is empty")

	err = r2.RemoveObject(ctx, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "objectKey is empty")

	_, err = r2.StatObject(ctx, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "objectKey is empty")

	assert.Equal(t, int64(0), atomic.LoadInt64(hits), "空 key 守卫必须零请求")
}

// TestCloudflareR2_ListObjectsPage_Stub 钉死 ListObjectsPage 共用路径
// （listObjectsV2Page + c.client）在三方法落地后行为逐字不变。
func TestCloudflareR2_ListObjectsPage_Stub(t *testing.T) {
	var cap capturedRequest
	const listXML = `<?xml version="1.0" encoding="UTF-8"?>` +
		`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
		`<Name>blog</Name><IsTruncated>false</IsTruncated>` +
		`<Contents><Key>hello.txt</Key><Size>14</Size><ETag>"e1"</ETag></Contents>` +
		`<CommonPrefixes><Prefix>dir/</Prefix></CommonPrefixes>` +
		`</ListBucketResult>`
	r2, hits := newStubR2(t, captureHandler(&cap, http.StatusOK, map[string]string{"Content-Type": "application/xml"}, listXML))

	page, err := r2.ListObjectsPage(context.Background(), "blog", "", "", false, 10)
	require.NoError(t, err)
	assert.Equal(t, http.MethodGet, cap.method)
	assert.Equal(t, "/blog", cap.path)
	assert.Contains(t, cap.query, "list-type=2")
	require.Len(t, page.Objects, 1)
	assert.Equal(t, "hello.txt", page.Objects[0].Key)
	assert.Equal(t, int64(14), page.Objects[0].Size)
	assert.Equal(t, `"e1"`, page.Objects[0].ETag)
	assert.Equal(t, []string{"dir/"}, page.DirPrefixes)
	assert.Empty(t, page.NextToken)
	assert.Equal(t, int64(1), atomic.LoadInt64(hits))
}
