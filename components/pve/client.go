// Package pve 提供对 Proxmox VE（PVE）REST API（/api2/json）的 Go 客户端。
//
// 能力（一期）：
//   - 只读监控：节点/VM(qemu)/CT(lxc) 列表与状态、CPU/内存/磁盘/网络使用率、
//     节点/guest 实时值与 rrddata 历史曲线
//   - 电源操作：start/stop/reboot/shutdown（stop 为强制断电，shutdown 为
//     qemu ACPI 优雅关机）
//   - 快照管理：列表/创建/回滚/删除（含内存快照开关）
//   - 生命周期：创建/删除 VM/CT（typed 常用字段 + Extra 全参数透传）、迁移
//   - 任务中心：PVE 异步任务（UPID）列表/状态/日志
//
// 认证：PVE API Token（Authorization: PVEAPIToken=user@realm!tokenid=secret），
// 经 WithToken 传整串头值（缺 PVEAPIToken= 前缀自动补齐）。PVE 默认使用
// 自签证书，内网场景经 WithInsecureSkipVerify 跳过校验（显式 opt-in，不默认
// 开启）。凭据不落代码，由调用方从配置中心/env 注入。
//
// 全部写操作（电源/快照/生命周期）在 PVE 侧为异步任务，本包返回 UPID 字符串，
// 进度经 GetTaskStatus 轮询。客户端不做自动重试（避免写操作双发），超时与
// TLS 经 Option 配置。
package pve

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
)

const (
	// DefaultTimeout 单请求缺省超时。
	DefaultTimeout = 30 * time.Second
	// APIBase PVE JSON API 路径前缀（/api2/json/nodes/...）。
	APIBase = "/api2/json"
	// AuthHeaderName 认证头。
	AuthHeaderName = "Authorization"
	// AuthHeaderValuePrefix API Token 头值前缀。
	AuthHeaderValuePrefix = "PVEAPIToken="
)

// Client PVE REST API 客户端。底层 resty.Client 并发安全，可全局复用。
// 零值不可用，必须经 NewClient 构造。
type Client struct {
	http    *resty.Client
	baseURL string // 形如 https://host:8006/api2/json
	token   string // 完整 Authorization 头值（含 PVEAPIToken= 前缀）
}

type config struct {
	endpoint string
	token    string
	insecure bool
	timeout  time.Duration
}

type Option func(*config)

// WithEndpoint PVE 根地址（必填），如 https://192.168.31.2:8006；尾部斜杠归一。
func WithEndpoint(endpoint string) Option {
	return func(c *config) { c.endpoint = strings.TrimRight(endpoint, "/") }
}

// WithToken 完整认证头值，即 "PVEAPIToken=user@realm!tokenid=secret" 整串
// （缺前缀自动补齐；user@realm!tokenid=secret 三段由调用方自行拼好）。
func WithToken(token string) Option {
	return func(c *config) { c.token = token }
}

// WithInsecureSkipVerify 跳过 TLS 证书校验。PVE 默认自签证书，仅建议在
// 可信内网使用；公网或跨信任域访问务必改为部署可信证书。
func WithInsecureSkipVerify() Option {
	return func(c *config) { c.insecure = true }
}

// WithTimeout 单请求超时（缺省 DefaultTimeout）。
func WithTimeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// NewClient 构造 PVE 客户端。endpoint 与 token 必填，缺失返回错误（不
// panic——凭据缺配置是运行时可预期的运维状态）。
func NewClient(opts ...Option) (*Client, error) {
	cfg := config{timeout: DefaultTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.endpoint == "" {
		return nil, errors.New("pve: endpoint is required")
	}
	if cfg.token == "" {
		return nil, errors.New("pve: token is required")
	}
	if !strings.HasPrefix(cfg.token, AuthHeaderValuePrefix) {
		cfg.token = AuthHeaderValuePrefix + cfg.token
	}

	httpClient := resty.New()
	if cfg.insecure {
		httpClient.SetTLSClientConfig(&tls.Config{InsecureSkipVerify: true}) //nolint:gosec // 显式 opt-in：自签证书内网场景
	}
	if cfg.timeout > 0 {
		httpClient.SetTimeout(cfg.timeout)
	}

	return &Client{
		http:    httpClient,
		baseURL: cfg.endpoint + APIBase,
		token:   cfg.token,
	}, nil
}

// APIError PVE 返回的非 2xx 响应。Message 为 PVE errors 对象拼装的可读文本
// （或原始 body 截断），供上层映射为业务错误码。
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("pve: %s %s: http %d: %s", e.Method, e.Path, e.StatusCode, e.Message)
}

// envelope PVE /api2/json 统一包裹：成功 {"data": ...}，失败 {"errors": ...}
// 或非 JSON 文本。
type envelope struct {
	Data   json.RawMessage `json:"data"`
	Errors json.RawMessage `json:"errors"`
}

// do 执行一次 PVE API 调用并解出 data 载荷。query 为 URL 查询参数，
// form 为 POST/PUT 表单参数（nil 表示无 body）。返回的 RawMessage 可为 nil
// （data 为 null / body 为空）。路径段中的特殊字符（UPID 的冒号等）由调用方
// 先经 url.PathEscape 转义。
func (c *Client) do(ctx context.Context, method, path string, query, form url.Values) (json.RawMessage, error) {
	req := c.http.R().
		SetContext(ctx).
		SetHeader(AuthHeaderName, c.token).
		SetHeader("Accept", "application/json")
	if len(query) > 0 {
		req = req.SetQueryParamsFromValues(query)
	}
	if len(form) > 0 {
		req = req.SetFormDataFromValues(form)
	}

	full := c.baseURL + path
	resp, err := req.Execute(method, full)
	if err != nil {
		return nil, fmt.Errorf("pve: %s %s: %w", method, path, err)
	}

	body := resp.Body()
	if code := resp.StatusCode(); code < 200 || code >= 300 {
		return nil, &APIError{
			StatusCode: code,
			Method:     method,
			Path:       path,
			Message:    extractErrorMessage(body),
		}
	}

	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, nil
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("pve: decode %s %s: %w", method, path, err)
	}
	if len(env.Errors) > 0 && strings.TrimSpace(string(env.Errors)) != "null" {
		return nil, &APIError{
			StatusCode: resp.StatusCode(),
			Method:     method,
			Path:       path,
			Message:    extractErrorMessage(body),
		}
	}
	return env.Data, nil
}

// get 是 do 的 GET 薄封装：调 do 并把 data 载荷解进 out。
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	data, err := c.do(ctx, "GET", path, query, nil)
	if err != nil {
		return err
	}
	return decodeData(path, data, out)
}

// decodeData 把 data 载荷解进 out；data 为 null/空时 out 保持零值（调用方
// 对列表接口统一按"空列表"处理）。
func decodeData(path string, data json.RawMessage, out any) error {
	if len(data) == 0 || strings.TrimSpace(string(data)) == "null" {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("pve: decode %s: %w", path, err)
	}
	return nil
}

// extractErrorMessage 从错误 body 提取可读信息：优先 {"errors": {...}} 对象
// （拼成 "key: value" 行，键按字典序排列保证输出确定——map 无序遍历会让同
// 一错误体的文案顺序漂移，干扰日志比对与测试断言），其次 {"message"/"status":
// ...}，退化为原文截断。失败信息不回传 token 等请求头内容。
func extractErrorMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "(empty body)"
	}
	var structured struct {
		Errors  map[string]json.RawMessage `json:"errors"`
		Message string                     `json:"message"`
		Status  string                     `json:"status"`
	}
	if err := json.Unmarshal(body, &structured); err == nil {
		keys := make([]string, 0, len(structured.Errors))
		for k := range structured.Errors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		for _, k := range keys {
			s := strings.Trim(strings.TrimSpace(string(structured.Errors[k])), `"`)
			if sb.Len() > 0 {
				sb.WriteString("; ")
			}
			sb.WriteString(k)
			sb.WriteString(": ")
			sb.WriteString(s)
		}
		if sb.Len() > 0 {
			return sb.String()
		}
		if structured.Message != "" {
			return structured.Message
		}
		if structured.Status != "" {
			return structured.Status
		}
	}
	const maxLen = 512
	if len(trimmed) > maxLen {
		return trimmed[:maxLen] + "...(truncated)"
	}
	return trimmed
}

// itoa 简写。
func itoa(i int) string { return strconv.Itoa(i) }
