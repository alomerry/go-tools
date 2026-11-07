package model

// Config 存储配置
type Config struct {
  Type       ClientType // 客户端类型
  Endpoint   string     // 服务端点
  AccessKey  string     // 访问密钥
  SecretKey  string     // 秘密密钥
  Region     string     // 区域（S3 需要）
  AccountId  string     // 账户 ID（R2 需要）
  SSL        bool       // 是否使用 SSL
  BucketName string     // 默认存储桶名称

  // FrpEndpoint 公网兜底端点（映射 apollo rust-fs.config 的 frpEndpoint，
  // json 大小写不敏感匹配，无需 tag）：rust-fs 数据面客户端遇网络类错误时
  // 经其重试一次（同凭据，见 components/oss/internal 兜底实现）。预签名
  // URL 的 frp 端点选择由消费方（homelab-backend 独立 presign 客户端）
  // 负责，与本字段的数据面兜底语义互不影响。
  FrpEndpoint string
}

// ClientType 存储类型枚举
type ClientType string

const (
  ClientTypeMinio  ClientType = "minio"
  ClientTypeR2     ClientType = "r2"
  ClientTypeKodo   ClientType = "kodo"
  ClientTypeRustFs ClientType = "rust-fs"
  ClientTypeS3     ClientType = "s3"
)

func ToConfig(clientType ClientType) Config {
  return Config{
    Type: clientType,
  }
}