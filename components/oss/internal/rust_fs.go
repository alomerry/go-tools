package internal

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/alomerry/go-tools/components/ext"
	"github.com/alomerry/go-tools/components/oss/meta"
	"github.com/alomerry/go-tools/model"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/alomerry/go-tools/static/env"
	"github.com/alomerry/go-tools/utils/files"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type RustFs struct {
	client *s3.Client
	// fallback 兜底端 S3 客户端（公网 frp 链路，同凭据）：数据面操作在主端
	// 网络类失败时经其重试一次，见 fallback.go。未配置兜底端或与主端相同时
	// 为 nil，行为与无兜底完全一致。
	fallback         *s3.Client
	endpoint         string
	fallbackEndpoint string
	bucket           string
}

func NewDefaultRustFs() (meta.OSSClient, error) {
	return newRustFs(
		env.GetRustfsEndpoint(),
		"",
		env.GetRustfsAccessKey(),
		env.GetRustfsSecretKey(),
	)
}

func NewRustFs(cfg model.Config) (meta.OSSClient, error) {
	if cfg.Endpoint == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		// return nil, errors.New("endpoint or accessKey or secretKey is empty")
		cfg = *ext.Apollo().RustFs()
	}

	return newRustFs(cfg.Endpoint, cfg.FrpEndpoint, cfg.AccessKey, cfg.SecretKey)
}

// newRustFs 构造 RustFs：endpoint 为主数据面端点；fallbackEndpoint 为公网
// 兜底端点（rust-fs.config 的 frpEndpoint），为空或与主端相同时不启用兜底。
// 构造纯配置无网络 I/O，端点不可达的代价只在首个请求发生时体现。
func newRustFs(endpoint, fallbackEndpoint, accessKey, secretKey string) (*RustFs, error) {
	client, err := newS3Client(endpoint, accessKey, secretKey)
	if err != nil {
		return nil, err
	}
	r := &RustFs{client: client, endpoint: endpoint}

	if fallbackEndpoint != "" && fallbackEndpoint != endpoint {
		fallback, err := newS3Client(fallbackEndpoint, accessKey, secretKey)
		if err != nil {
			return nil, err
		}
		r.fallback = fallback
		r.fallbackEndpoint = fallbackEndpoint
	}

	return r, nil
}

func newS3Client(endpoint, accessKey, secretKey string) (*s3.Client, error) {
	resolver := aws.EndpointResolverWithOptionsFunc(
		func(service, region string, options ...interface{}) (aws.Endpoint, error) {
			return aws.Endpoint{
				URL: endpoint,
			}, nil
		})

	cfg, err := config.LoadDefaultConfig(context.TODO(),
		config.WithEndpointResolverWithOptions(resolver),
		config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(
				accessKey,
				secretKey,
				cons.EmptyStr,
			)),
		config.WithRegion("auto"),
	)
	if err != nil {
		return nil, err
	}

	// build S3 client
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = true
	}), nil
}

// UploadFromLocal uploads a local file to the bound bucket. It is a convenience
// helper on top of PutObject and is not part of the meta.OSSClient contract.
// Body 为刚打开的 *os.File（可重放且从 0 起），兜底重试前直接回卷到文件头
// （见 fallback.go）。
func (r *RustFs) UploadFromLocal(ctx context.Context, filePath, ossPath string) (any, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	resp, err := withFallback(r, func(client *s3.Client) (*s3.PutObjectOutput, error) {
		return client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      &r.bucket,
			Key:         &ossPath,
			Body:        file,
			ContentType: aws.String(contentTypeByObjectKey(ossPath)),
		})
	}, func() error {
		_, serr := file.Seek(0, io.SeekStart)
		return serr
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// PutObject 兜底仅对可重放 body（io.Seeker）启用，重试前回卷到初始位置；
// 不可重放 body、位置捕获失败或回卷失败时仅主端执行（body 状态不确定时
// 重传会静默截断数据，宁失败也不发不完整数据，见 withFallback）。
func (r *RustFs) PutObject(ctx context.Context, objectKey string, reader io.Reader, objectSize int64) error {
	input := &s3.PutObjectInput{
		Bucket:      &r.bucket,
		Key:         &objectKey,
		Body:        reader,
		ContentType: aws.String(contentTypeByObjectKey(objectKey)),
	}
	if objectSize > 0 {
		input.ContentLength = aws.Int64(objectSize)
	}

	put := func(client *s3.Client) (*s3.PutObjectOutput, error) {
		return client.PutObject(ctx, input)
	}
	seeker, replayable := reader.(io.Seeker)
	if !replayable {
		_, err := put(r.client)
		return err
	}
	offset, serr := seeker.Seek(0, io.SeekCurrent)
	if serr != nil {
		// 位置捕获失败：重放基准缺失，放弃兜底仅主端执行。
		_, err := put(r.client)
		return err
	}
	_, err := withFallback(r, put, func() error {
		_, serr := seeker.Seek(offset, io.SeekStart)
		return serr
	})
	return err
}

func (r *RustFs) GetObject(ctx context.Context, objectKey string) (io.ReadCloser, error) {
	resp, err := withFallback(r, func(client *s3.Client) (*s3.GetObjectOutput, error) {
		return client.GetObject(ctx, &s3.GetObjectInput{
			Bucket: &r.bucket,
			Key:    &objectKey,
		})
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (r *RustFs) DownloadToFile(ctx context.Context, objectKey string) (string, error) {
	resp, err := withFallback(r, func(client *s3.Client) (*s3.GetObjectOutput, error) {
		return client.GetObject(ctx, &s3.GetObjectInput{
			Bucket: &r.bucket,
			Key:    &objectKey,
		})
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	return files.CreateTempFile(ctx, files.GetFileName(objectKey), func(file *os.File) error {
		_, err := io.Copy(file, resp.Body)
		return err
	})
}

func (r *RustFs) RemoveObject(ctx context.Context, objectKey string) error {
	_, err := withFallback(r, func(client *s3.Client) (*s3.DeleteObjectOutput, error) {
		return client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: &r.bucket,
			Key:    &objectKey,
		})
	})
	return err
}

func (r *RustFs) StatObject(ctx context.Context, objectKey string) (meta.ObjectInfo, error) {
	resp, err := withFallback(r, func(client *s3.Client) (*s3.HeadObjectOutput, error) {
		return client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: &r.bucket,
			Key:    &objectKey,
		})
	})
	if err != nil {
		return meta.ObjectInfo{}, err
	}

	info := meta.ObjectInfo{
		Key:          objectKey,
		Size:         aws.ToInt64(resp.ContentLength),
		LastModified: aws.ToTime(resp.LastModified),
	}
	if resp.ETag != nil {
		info.ETag = *resp.ETag
	}
	if resp.ContentType != nil {
		info.ContentType = *resp.ContentType
	}
	return info, nil
}

// PresignedGetObject/PresignedPutObject 为纯签名（无网络 I/O），错误只可能
// 来自签名/入参而非链路，不参与兜底；预签名 URL 落在哪个 host 由调用方选择
// 的客户端（public/frp presign 客户端）决定。
func (r *RustFs) PresignedGetObject(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
	presigner := s3.NewPresignClient(r.client)
	req, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: &r.bucket,
		Key:    &objectKey,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (r *RustFs) PresignedPutObject(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
	presigner := s3.NewPresignClient(r.client)
	req, err := presigner.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: &r.bucket,
		Key:    &objectKey,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// CreateBucket 兜底重试非幂等边界：主端网络类失败时请求可能已在服务端生效
// （响应未达），兜底端重试同凭据同桶会回 409 BucketAlreadyOwnedByYou——该码
// 即「同凭据已拥有=目标终态达成」，配置了兜底端时归一为成功；他人持有
// （BucketAlreadyExists）仍为真实冲突原样透出。仅 CreateBucket 有此处理
// （其余操作天然幂等或语义上不需要）；未配置兜底端时保持存量报错行为。
func (r *RustFs) CreateBucket(ctx context.Context, bucketName string) error {
	_, err := withFallback(r, func(client *s3.Client) (*s3.CreateBucketOutput, error) {
		return client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &bucketName})
	})
	if err != nil && r.fallback != nil {
		var owned *types.BucketAlreadyOwnedByYou
		if errors.As(err, &owned) {
			return nil
		}
	}
	return err
}

func (r *RustFs) ListObjects(ctx context.Context, bucketName string, prefix string, recursive bool) ([]meta.ObjectInfo, error) {
	input := &s3.ListObjectsV2Input{
		Bucket: &bucketName,
	}
	if prefix != "" {
		input.Prefix = &prefix
	}
	// When not recursive, use "/" as the delimiter so only the current
	// "directory" level is returned (CommonPrefixes holds the sub-prefixes).
	if !recursive {
		delim := "/"
		input.Delimiter = &delim
	}

	return withFallback(r, func(client *s3.Client) ([]meta.ObjectInfo, error) {
		paginator := s3.NewListObjectsV2Paginator(client, input)
		results := make([]meta.ObjectInfo, 0)
		for paginator.HasMorePages() {
			page, err := paginator.NextPage(ctx)
			if err != nil {
				return nil, err
			}
			for _, obj := range page.Contents {
				info := meta.ObjectInfo{
					Key:          aws.ToString(obj.Key),
					Size:         aws.ToInt64(obj.Size),
					LastModified: aws.ToTime(obj.LastModified),
				}
				if obj.ETag != nil {
					info.ETag = *obj.ETag
				}
				results = append(results, info)
			}
		}
		return results, nil
	})
}

func (r *RustFs) RemoveBucket(ctx context.Context, bucketName string) error {
	_, err := withFallback(r, func(client *s3.Client) (*s3.DeleteBucketOutput, error) {
		return client.DeleteBucket(ctx, &s3.DeleteBucketInput{
			Bucket: &bucketName,
		})
	})
	return err
}

func (r *RustFs) ListBuckets(ctx context.Context) ([]meta.Bucket, error) {
	return withFallback(r, func(client *s3.Client) ([]meta.Bucket, error) {
		paginator := s3.NewListBucketsPaginator(client, &s3.ListBucketsInput{})
		results := make([]meta.Bucket, 0)
		for paginator.HasMorePages() {
			page, err := paginator.NextPage(ctx)
			if err != nil {
				return nil, err
			}
			for _, bucket := range page.Buckets {
				results = append(results, meta.Bucket{
					Name:         aws.ToString(bucket.Name),
					CreationDate: aws.ToTime(bucket.CreationDate),
				})
			}
		}
		return results, nil
	})
}

func (r *RustFs) ListObjectsPage(ctx context.Context, bucketName string, prefix string, continuationToken string, recursive bool, maxKeys int32) (meta.ObjectPage, error) {
	// 与 R2 共用 ListObjectsV2 单页语义（见 listObjectsV2Page）
	return withFallback(r, func(client *s3.Client) (meta.ObjectPage, error) {
		return listObjectsV2Page(ctx, client, bucketName, prefix, continuationToken, recursive, maxKeys)
	})
}

// listObjectsV2Page 执行一次 ListObjectsV2 单页调用：continuationToken/
// maxKeys 原样透传，非 recursive 时 delimiter="/"，CommonPrefixes 映射为
// DirPrefixes，NextContinuationToken 为空表示没有更多页。RustFs 与 R2 共用。
func listObjectsV2Page(ctx context.Context, client *s3.Client, bucketName string, prefix string, continuationToken string, recursive bool, maxKeys int32) (meta.ObjectPage, error) {
	input := &s3.ListObjectsV2Input{
		Bucket: &bucketName,
	}
	if prefix != "" {
		input.Prefix = &prefix
	}
	if continuationToken != "" {
		input.ContinuationToken = &continuationToken
	}
	if maxKeys > 0 {
		input.MaxKeys = &maxKeys
	}
	if !recursive {
		delim := "/"
		input.Delimiter = &delim
	}

	output, err := client.ListObjectsV2(ctx, input)
	if err != nil {
		return meta.ObjectPage{}, err
	}

	page := meta.ObjectPage{
		Objects:     make([]meta.ObjectInfo, 0, len(output.Contents)),
		DirPrefixes: make([]string, 0, len(output.CommonPrefixes)),
	}
	for _, obj := range output.Contents {
		info := meta.ObjectInfo{
			Key:          aws.ToString(obj.Key),
			Size:         aws.ToInt64(obj.Size),
			LastModified: aws.ToTime(obj.LastModified),
		}
		if obj.ETag != nil {
			info.ETag = *obj.ETag
		}
		page.Objects = append(page.Objects, info)
	}
	for _, cp := range output.CommonPrefixes {
		page.DirPrefixes = append(page.DirPrefixes, aws.ToString(cp.Prefix))
	}
	page.NextToken = aws.ToString(output.NextContinuationToken)
	return page, nil
}

// Bucket returns a new RustFs bound to the given bucket, sharing the same S3
// client. The returned client operates only on that bucket for the
// object-level methods (PutObject/GetObject/...); bucket-level methods
// (CreateBucket/RemoveBucket/ListObjects) still take an explicit bucketName.
func (r *RustFs) Bucket(_ context.Context, bucketName string) meta.OSSClient {
	return &RustFs{
		client:           r.client,
		fallback:         r.fallback,
		endpoint:         r.endpoint,
		fallbackEndpoint: r.fallbackEndpoint,
		bucket:           bucketName,
	}
}

// --- 桶配置（meta.OSSClient 扩展）：全部委托 internal/bucket_config.go 的
// S3 共享实现，双实例（rustfs/R2）同语义；R2 不支持项由共享层归一为
// meta.ErrBucketConfigUnsupported。数据面调用统一经 withFallback 兜底。 ---

func (r *RustFs) GetBucketPolicy(ctx context.Context, bucketName string) (string, error) {
	return withFallback(r, func(client *s3.Client) (string, error) {
		return s3GetBucketPolicy(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketPolicy(ctx context.Context, bucketName string, policyJSON string) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketPolicy(ctx, client, bucketName, policyJSON)
	})
	return err
}

func (r *RustFs) GetBucketLifecycle(ctx context.Context, bucketName string) ([]meta.LifecycleRule, error) {
	return withFallback(r, func(client *s3.Client) ([]meta.LifecycleRule, error) {
		return s3GetBucketLifecycle(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketLifecycle(ctx context.Context, bucketName string, rules []meta.LifecycleRule) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketLifecycle(ctx, client, bucketName, rules)
	})
	return err
}

func (r *RustFs) GetBucketVersioning(ctx context.Context, bucketName string) (meta.BucketVersioning, error) {
	return withFallback(r, func(client *s3.Client) (meta.BucketVersioning, error) {
		return s3GetBucketVersioning(ctx, client, bucketName)
	})
}

func (r *RustFs) SetBucketVersioning(ctx context.Context, bucketName string, enabled bool) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3SetBucketVersioning(ctx, client, bucketName, enabled)
	})
	return err
}

func (r *RustFs) GetBucketEncryption(ctx context.Context, bucketName string) (meta.BucketEncryption, error) {
	return withFallback(r, func(client *s3.Client) (meta.BucketEncryption, error) {
		return s3GetBucketEncryption(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketEncryption(ctx context.Context, bucketName string, cfg meta.BucketEncryption) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketEncryption(ctx, client, bucketName, cfg)
	})
	return err
}

func (r *RustFs) GetBucketCORS(ctx context.Context, bucketName string) ([]meta.CORSRule, error) {
	return withFallback(r, func(client *s3.Client) ([]meta.CORSRule, error) {
		return s3GetBucketCORS(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketCORS(ctx context.Context, bucketName string, rules []meta.CORSRule) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketCORS(ctx, client, bucketName, rules)
	})
	return err
}

func (r *RustFs) GetBucketReferer(ctx context.Context, bucketName string) (meta.RefererConfig, error) {
	return withFallback(r, func(client *s3.Client) (meta.RefererConfig, error) {
		return s3GetBucketReferer(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketReferer(ctx context.Context, bucketName string, cfg meta.RefererConfig) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketReferer(ctx, client, bucketName, cfg)
	})
	return err
}

func (r *RustFs) GetBucketQuota(ctx context.Context, bucketName string) (meta.BucketQuota, error) {
	return withFallback(r, func(client *s3.Client) (meta.BucketQuota, error) {
		return s3GetBucketQuota(ctx, client, bucketName)
	})
}

func (r *RustFs) PutBucketQuota(ctx context.Context, bucketName string, quota meta.BucketQuota) error {
	_, err := withFallback(r, func(client *s3.Client) (struct{}, error) {
		return struct{}{}, s3PutBucketQuota(ctx, client, bucketName, quota)
	})
	return err
}
