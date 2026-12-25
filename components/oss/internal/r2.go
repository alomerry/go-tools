package internal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/alomerry/go-tools/components/oss/meta"
	"github.com/alomerry/go-tools/model"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/alomerry/go-tools/utils/files"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type CloudflareR2 struct {
	client *s3.Client
	bucket string
}

func NewDefaultCloudflareR2(cfg model.Config) (*CloudflareR2, error) {
	// 任一凭证为空即拒绝（原 && 优先级使半配置——有 key 没 secret——绕过校验）
	if cfg.AccountId == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("accountId or accessKey or secretKey is empty")
	}

	return newCloudflareR2(cfg.AccountId, cfg.AccessKey, cfg.SecretKey)
}

func newCloudflareR2(accountId, r2Key, r2Secret string) (*CloudflareR2, error) {
	c := &CloudflareR2{}
	r2Resolver := aws.EndpointResolverWithOptionsFunc(
		func(service, region string, options ...interface{}) (aws.Endpoint, error) {
			return aws.Endpoint{
				URL: fmt.Sprintf("https://%s.r2.cloudflarestorage.com", accountId),
			}, nil
		})

	cfg, err := config.LoadDefaultConfig(context.TODO(),
		config.WithEndpointResolverWithOptions(r2Resolver),
		config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(
				r2Key,
				r2Secret,
				cons.EmptyStr,
			)),
		config.WithRegion("auto"),
	)
	if err != nil {
		return nil, err
	}

	c.client = s3.NewFromConfig(cfg)

	return c, nil
}

func (c *CloudflareR2) UploadFromLocal(ctx context.Context, bucket, filePath, ossPath string) (any, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &bucket,
		Key:         &ossPath,
		Body:        file,
		ContentType: aws.String(contentTypeByObjectKey(ossPath)),
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// PutObject 经 R2 S3 兼容端点（https://<account>.r2.cloudflarestorage.com，
// region=auto，见 newCloudflareR2）真实写入，语义与 RustFs.PutObject 对齐：
// ContentType 按 contentTypeByObjectKey 推断，ContentLength 仅 objectSize>0
// 时设置，错误原样透出；空 objectKey 前置拒绝不发请求（rust_fs 无此守卫，
// R2 侧按库维护口径补齐）。
func (c *CloudflareR2) PutObject(ctx context.Context, objectKey string, reader io.Reader, objectSize int64) error {
	if objectKey == "" {
		return errors.New("objectKey is empty")
	}
	input := &s3.PutObjectInput{
		Bucket:      &c.bucket,
		Key:         &objectKey,
		Body:        reader,
		ContentType: aws.String(contentTypeByObjectKey(objectKey)),
	}
	if objectSize > 0 {
		input.ContentLength = aws.Int64(objectSize)
	}
	_, err := c.client.PutObject(ctx, input)
	return err
}

func (c *CloudflareR2) GetObject(ctx context.Context, objectKey string) (io.ReadCloser, error) {
	//TODO implement me
	return nil, errors.New("not implemented")
}

func (c *CloudflareR2) DownloadToFile(ctx context.Context, objectKey string) (string, error) {
	result, err := c.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(fmt.Sprintf("%s/%s", c.bucket, objectKey)),
	})
	if err != nil {
		return "", err
	}
	defer result.Body.Close()

	fileFullPath, err := files.CreateTempFile(ctx, files.GetFileName(objectKey), func(file *os.File) error {
		_, err = io.Copy(file, result.Body)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	return fileFullPath, nil
}

// RemoveObject 经 R2 S3 兼容端点（newCloudflareR2 构造口径）真实删除，
// 语义与 RustFs.RemoveObject 对齐（DeleteObject，错误原样透出）；空
// objectKey 前置拒绝不发请求（rust_fs 无此守卫，R2 侧按库维护口径补齐）。
func (c *CloudflareR2) RemoveObject(ctx context.Context, objectKey string) error {
	if objectKey == "" {
		return errors.New("objectKey is empty")
	}
	_, err := c.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: &c.bucket,
		Key:    &objectKey,
	})
	return err
}

// StatObject 经 R2 S3 兼容端点（newCloudflareR2 构造口径）HeadObject 真实
// 查询，字段填充与 RustFs.StatObject 逐字对齐（Key=objectKey，Size/
// LastModified 直映射，ETag/ContentType 非 nil 才填）；对象不存在时错误
// 原样透出 AWS SDK 错误（types.NotFound / APIError code="NotFound"，与
// rust_fs 同口径，meta 无 NotFound 哨兵，可以 isNotFoundCode 判定）；空
// objectKey 前置拒绝不发请求（rust_fs 无此守卫，R2 侧按库维护口径补齐）。
func (c *CloudflareR2) StatObject(ctx context.Context, objectKey string) (meta.ObjectInfo, error) {
	if objectKey == "" {
		return meta.ObjectInfo{}, errors.New("objectKey is empty")
	}
	resp, err := c.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: &c.bucket,
		Key:    &objectKey,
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

// PresignedGetObject/PresignedPutObject 本轮保持 not implemented 存根：
// 预签名 URL 的端点/寻址口径（R2 虚拟主机 vs 自定义域）未经真机验证，
// 待确认后再实现，避免签出错误端点的 URL（见 rust_fs 同名实现口径）。

func (c *CloudflareR2) PresignedGetObject(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
	//TODO implement me
	return "", errors.New("not implemented")
}

func (c *CloudflareR2) PresignedPutObject(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
	//TODO implement me
	return "", errors.New("not implemented")
}

func (c *CloudflareR2) CreateBucket(ctx context.Context, bucketName string) error {
	//TODO implement me
	return errors.New("not implemented")
}

func (c *CloudflareR2) ListObjects(ctx context.Context, bucketName string, prefix string, recursive bool) ([]meta.ObjectInfo, error) {
	//TODO implement me
	return nil, errors.New("not implemented")
}

func (c *CloudflareR2) RemoveBucket(ctx context.Context, bucketName string) error {
	//TODO implement me
	return errors.New("not implemented")
}

func (c *CloudflareR2) ListBuckets(ctx context.Context) ([]meta.Bucket, error) {
	// R2 与 S3 兼容，ListBuckets 返回账户下全部桶（R2 无分页语义，一次全量返回）
	output, err := c.client.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}

	results := make([]meta.Bucket, 0, len(output.Buckets))
	for _, bucket := range output.Buckets {
		results = append(results, meta.Bucket{
			Name:         aws.ToString(bucket.Name),
			CreationDate: aws.ToTime(bucket.CreationDate),
		})
	}
	return results, nil
}

func (c *CloudflareR2) ListObjectsPage(ctx context.Context, bucketName string, prefix string, continuationToken string, recursive bool, maxKeys int32) (meta.ObjectPage, error) {
	// 与 RustFs 共用 ListObjectsV2 单页语义（rust_fs.go listObjectsV2Page）
	return listObjectsV2Page(ctx, c.client, bucketName, prefix, continuationToken, recursive, maxKeys)
}

func (c *CloudflareR2) Bucket(_ context.Context, bucketName string) meta.OSSClient {
	return &CloudflareR2{
		client: c.client,
		bucket: bucketName,
	}
}

// --- 桶配置（meta.OSSClient 扩展）：与 RustFs 共用 S3 实现
// （internal/bucket_config.go）；R2 不支持项归一为
// meta.ErrBucketConfigUnsupported，调用方降级展示。 ---

func (c *CloudflareR2) GetBucketPolicy(ctx context.Context, bucketName string) (string, error) {
	return s3GetBucketPolicy(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketPolicy(ctx context.Context, bucketName string, policyJSON string) error {
	return s3PutBucketPolicy(ctx, c.client, bucketName, policyJSON)
}

func (c *CloudflareR2) GetBucketLifecycle(ctx context.Context, bucketName string) ([]meta.LifecycleRule, error) {
	return s3GetBucketLifecycle(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketLifecycle(ctx context.Context, bucketName string, rules []meta.LifecycleRule) error {
	return s3PutBucketLifecycle(ctx, c.client, bucketName, rules)
}

func (c *CloudflareR2) GetBucketVersioning(ctx context.Context, bucketName string) (meta.BucketVersioning, error) {
	return s3GetBucketVersioning(ctx, c.client, bucketName)
}

func (c *CloudflareR2) SetBucketVersioning(ctx context.Context, bucketName string, enabled bool) error {
	return s3SetBucketVersioning(ctx, c.client, bucketName, enabled)
}

func (c *CloudflareR2) GetBucketEncryption(ctx context.Context, bucketName string) (meta.BucketEncryption, error) {
	return s3GetBucketEncryption(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketEncryption(ctx context.Context, bucketName string, cfg meta.BucketEncryption) error {
	return s3PutBucketEncryption(ctx, c.client, bucketName, cfg)
}

func (c *CloudflareR2) GetBucketCORS(ctx context.Context, bucketName string) ([]meta.CORSRule, error) {
	return s3GetBucketCORS(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketCORS(ctx context.Context, bucketName string, rules []meta.CORSRule) error {
	return s3PutBucketCORS(ctx, c.client, bucketName, rules)
}

func (c *CloudflareR2) GetBucketReferer(ctx context.Context, bucketName string) (meta.RefererConfig, error) {
	return s3GetBucketReferer(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketReferer(ctx context.Context, bucketName string, cfg meta.RefererConfig) error {
	return s3PutBucketReferer(ctx, c.client, bucketName, cfg)
}

func (c *CloudflareR2) GetBucketQuota(ctx context.Context, bucketName string) (meta.BucketQuota, error) {
	return s3GetBucketQuota(ctx, c.client, bucketName)
}

func (c *CloudflareR2) PutBucketQuota(ctx context.Context, bucketName string, quota meta.BucketQuota) error {
	return s3PutBucketQuota(ctx, c.client, bucketName, quota)
}
