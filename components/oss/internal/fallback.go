package internal

import (
	"context"
	"errors"
	"net"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/sirupsen/logrus"
)

// rust-fs 数据面兜底：主 endpoint（内网直连地址）网络类失败时，用兜底
// endpoint（公网 frp 链路，同凭据）重试一次，保证内网抖动/不可达时数据面
// 操作仍可用。
//
// 兜底边界（避免掩盖真实问题）：
//   - 仅传输层网络错误触发（连接被拒/连接超时/DNS 失败/TLS 握手失败，见
//     isNetworkError）；HTTP 4xx/5xx 业务响应（签名错/不存在/服务端拒绝）
//     不兜底，原样透出
//   - presign 方法为纯签名（无网络 I/O），不参与兜底；预签名 URL 的
//     public/frp 端点选择由调用方（homelab-backend 独立 presign 客户端）负责
//   - 携带 body 的写操作（PutObject/UploadFromLocal）仅 body 可重放
//     （io.Seeker）时兜底，重试前回卷，避免半程读取后重传静默截断数据
//   - GetObject/DownloadToFile 的兜底覆盖建连/响应头阶段的传输失败；body
//     流式读取中途断链不重试（保持流式契约，调用方自行决定整体重试）

// withFallback 在主端执行 fn；失败且为网络类错误、存在兜底端时，经兜底端
// 重试一次。beforeRetry 在重试前调用（如 body 回卷等重放准备），可为 nil。
// 兜底也失败时返回兜底错误（主端错误摘要已由日志承载，兜底错误对调用方
// 更具可读性）。
func withFallback[T any](r *RustFs, fn func(client *s3.Client) (T, error), beforeRetry ...func()) (T, error) {
	resp, err := fn(r.client)
	if err == nil || r.fallback == nil || !isNetworkError(err) {
		return resp, err
	}
	logrus.Warnf("rustfs data-plane fallback: primary endpoint %s network error (%v), retrying once via %s",
		r.endpoint, err, r.fallbackEndpoint)
	for _, f := range beforeRetry {
		f()
	}
	resp, err = fn(r.fallback)
	if err != nil {
		logrus.Warnf("rustfs data-plane fallback: fallback endpoint %s failed (%v)", r.fallbackEndpoint, err)
	}
	return resp, err
}

// isNetworkError 判定错误是否为传输层网络错误（连接被拒/连接超时/DNS 失败/
// TLS 握手失败等）。aws-sdk-go-v2 的传输失败均出自 http.Client.Do，错误链
// 必含 *url.Error（实现 net.Error，内层为 *net.OpError/*net.DNSError/TLS
// 错误），据此判定；HTTP 4xx/5xx 响应错误（smithyhttp.ResponseError）不含
// net.Error，不会被误判。不采用 SDK 的 retryable 判定：5xx 亦可重试但属
// 服务端错误，按需求不得兜底。调用方主动取消/整体超时
// （context.Canceled/DeadlineExceeded）不属于网络故障，显式排除——重试注定
// 超出调用方预算；链路上的传输超时不受影响（超时错误为 os 级而非 context
// 级，仍命中 net.Error）。
func isNetworkError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}
