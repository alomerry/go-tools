package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// UPID PVE 异步任务唯一标识（Unique Process ID），形如：
//
//	UPID:<node>:<pid>:<pstart>:<starttime>:<dtype>:<id>:<user>:
//
// 7 个冒号分隔字段 + 尾随冒号。所有写操作（电源/快照/创建/删除/迁移）在
// PVE 侧立即返回 UPID，执行进度经任务接口轮询。
type UPID struct {
	// Node 执行节点。
	Node string
	// PID 进程号。
	PID int
	// PStart 进程启动时刻（内核 jiffies，仅用于 UPID 唯一性）。
	PStart int
	// StartTime 任务开始时间（Unix 秒）。
	StartTime int64
	// TaskType 任务类型（如 vzdump/qmigrate/vzstart/qmcreate）。
	TaskType string
	// Target 作用对象（guest 场景为 vmid 字符串；节点级任务为空）。
	Target string
	// User 发起用户（API token 场景形如 root@pam!tokenid）。
	User string
}

// ParseUPID 解析 UPID 字符串。容忍多段冒号（PVE 8.x 用户名可含转义冒号？
// 实际 PVE 对 user 中的冒号做 \\ 转义，本实现按最少 7 段从左取前 7 段，
// 剩余并入 user——宽松解析，不因版本漂移崩）。
func ParseUPID(s string) (*UPID, error) {
	if !strings.HasPrefix(s, "UPID:") {
		return nil, fmt.Errorf("pve: invalid UPID %q", s)
	}
	body := strings.TrimPrefix(s, "UPID:")
	parts := strings.Split(body, ":")
	if len(parts) < 7 {
		return nil, fmt.Errorf("pve: invalid UPID %q (want >=7 fields, got %d)", s, len(parts))
	}
	// 尾随冒号产生空段：PVE UPID 以 ':' 结尾，去掉末尾空段后 user 字段归位。
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	pid, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("pve: invalid UPID %q pid: %w", s, err)
	}
	pstart, err := strconv.Atoi(parts[2])
	if err != nil {
		return nil, fmt.Errorf("pve: invalid UPID %q pstart: %w", s, err)
	}
	startTime, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("pve: invalid UPID %q starttime: %w", s, err)
	}
	return &UPID{
		Node:      parts[0],
		PID:       pid,
		PStart:    pstart,
		StartTime: startTime,
		TaskType:  parts[4],
		Target:    parts[5],
		// 尾随冒号产生空段，join 回去保真。
		User: strings.Join(parts[6:], ":"),
	}, nil
}

// postUPID POST 一个"返回 UPID"的端点（写操作统一出口），解码 {"data":
// "UPID:..."} 并回验前缀。
func (c *Client) postUPID(ctx context.Context, path string, form url.Values) (string, error) {
	data, err := c.do(ctx, "POST", path, nil, form)
	if err != nil {
		return "", err
	}
	var upid string
	if err := decodeData(path, data, &upid); err != nil {
		return "", err
	}
	if !strings.HasPrefix(upid, "UPID:") {
		return "", fmt.Errorf("pve: %s: unexpected non-UPID response %q", path, upid)
	}
	return upid, nil
}

// deleteUPID 同 postUPID，走 DELETE（快照删除等）。
func (c *Client) deleteUPID(ctx context.Context, path string, query url.Values) (string, error) {
	data, err := c.do(ctx, "DELETE", path, query, nil)
	if err != nil {
		return "", err
	}
	var upid string
	if err := decodeData(path, data, &upid); err != nil {
		return "", err
	}
	if upid != "" && !strings.HasPrefix(upid, "UPID:") {
		return "", fmt.Errorf("pve: %s: unexpected non-UPID response %q", path, upid)
	}
	return upid, nil
}

// rawTask /nodes/{node}/tasks 列表与 /tasks/{upid} 状态的原始形状。status
// 语义随来源浮动：running（运行中）/ OK（成功）/ 其他文本（失败原因）。
type rawTask struct {
	UPID      string `json:"upid"`
	Node      string `json:"node"`
	Type      string `json:"type"`
	ID        string `json:"id"`
	User      string `json:"user"`
	StartTime Number `json:"starttime"`
	EndTime   Number `json:"endtime"`
	Status    string `json:"status"`
	PID       Number `json:"pid"`
	PStart    Number `json:"pstart"`
}

// Task 归一后的任务信息。
type Task struct {
	// UPID 原始任务标识（回传 PVE 查询用）。
	UPID string `json:"upid"`
	// Node 执行节点。
	Node string `json:"node"`
	// TaskType 任务类型（vzdump/qmigrate/vzstart/...）。
	TaskType string `json:"taskType"`
	// Target 作用对象（guest 场景为 vmid 字符串）。
	Target string `json:"target"`
	// User 发起用户。
	User string `json:"user"`
	// StartTime 开始时间（Unix 秒）。
	StartTime int64 `json:"startTime"`
	// EndTime 结束时间（Unix 秒；0 = 运行中）。
	EndTime int64 `json:"endTime"`
	// Status running | ok | error（归一口径，见 normalizeTask）。
	Status string `json:"status"`
	// ExitStatus 失败原因（ok/running 为空）。
	ExitStatus string `json:"exitStatus"`
}

// statusRunning / statusOK / statusError Task.Status 归一枚举。
const (
	TaskStatusRunning = "running"
	TaskStatusOK      = "ok"
	TaskStatusError   = "error"
)

// normalizeTask 把 rawTask 归一为 Task：
//   - status=="running" 或无 status 且无 endtime → running；
//   - status=="OK" → ok；
//   - 其余文本 → error，文本进 ExitStatus（PVE 把失败原因直接写在 status）。
func normalizeTask(raw rawTask) Task {
	t := Task{
		UPID:      raw.UPID,
		Node:      raw.Node,
		TaskType:  raw.Type,
		Target:    raw.ID,
		User:      raw.User,
		StartTime: raw.StartTime.Int64(),
		EndTime:   raw.EndTime.Int64(),
	}
	switch raw.Status {
	case "", TaskStatusRunning:
		t.Status = TaskStatusRunning
	case "OK":
		t.Status = TaskStatusOK
	default:
		t.Status = TaskStatusError
		t.ExitStatus = raw.Status
	}
	// 列表项缺 node/type 等字段时从 UPID 反解补齐（UPID 自带全部元数据）。
	if (t.Node == "" || t.TaskType == "") && t.UPID != "" {
		if u, err := ParseUPID(t.UPID); err == nil {
			if t.Node == "" {
				t.Node = u.Node
			}
			if t.TaskType == "" {
				t.TaskType = u.TaskType
			}
			if t.Target == "" {
				t.Target = u.Target
			}
			if t.User == "" {
				t.User = u.User
			}
			if t.StartTime == 0 {
				t.StartTime = u.StartTime
			}
		}
	}
	return t
}

// decodeTasks 解 data 为 rawTask 数组并归一。
func decodeTasks(path string, data json.RawMessage) ([]Task, error) {
	var raws []rawTask
	if err := decodeData(path, data, &raws); err != nil {
		return nil, err
	}
	tasks := make([]Task, 0, len(raws))
	for _, r := range raws {
		tasks = append(tasks, normalizeTask(r))
	}
	return tasks, nil
}

// ListTasks 节点任务列表（GET /nodes/{node}/tasks，最近的先返回；PVE 默认
// 只回最近若干条，limit 交由 PVE 截断，0 表示用 PVE 缺省）。含已结束任务。
func (c *Client) ListTasks(ctx context.Context, node string, limit int) ([]Task, error) {
	if node == "" {
		return nil, errors.New("pve: node is required")
	}
	var query url.Values
	if limit > 0 {
		query = url.Values{"limit": []string{itoa(limit)}}
	}
	data, err := c.do(ctx, "GET", "/nodes/"+url.PathEscape(node)+"/tasks", query, nil)
	if err != nil {
		return nil, err
	}
	return decodeTasks("/nodes/"+node+"/tasks", data)
}

// ListClusterTasks 全集群运行中任务（GET /cluster/tasks；只含 running，
// 不含历史）。
func (c *Client) ListClusterTasks(ctx context.Context) ([]Task, error) {
	data, err := c.do(ctx, "GET", "/cluster/tasks", nil, nil)
	if err != nil {
		return nil, err
	}
	return decodeTasks("/cluster/tasks", data)
}

// GetTaskStatus 单任务状态（GET /nodes/{node}/tasks/{upid}）。upid 含冒号，
// 路径段已转义。
func (c *Client) GetTaskStatus(ctx context.Context, node, upid string) (*Task, error) {
	if node == "" {
		return nil, errors.New("pve: node is required")
	}
	if upid == "" {
		return nil, errors.New("pve: upid is required")
	}
	data, err := c.do(ctx, "GET", taskPath(node, upid), nil, nil)
	if err != nil {
		return nil, err
	}
	var raw rawTask
	if err := decodeData(taskPath(node, upid), data, &raw); err != nil {
		return nil, err
	}
	raw.UPID = upid
	if raw.Node == "" {
		raw.Node = node
	}
	t := normalizeTask(raw)
	return &t, nil
}

// GetTaskLog 任务日志尾部（GET /nodes/{node}/tasks/{upid}/log）。
// start/limit 为行窗口（0 起），limit<=0 用 PVE 缺省（50）。
func (c *Client) GetTaskLog(ctx context.Context, node, upid string, start, limit int) ([]string, error) {
	if node == "" {
		return nil, errors.New("pve: node is required")
	}
	if upid == "" {
		return nil, errors.New("pve: upid is required")
	}
	q := url.Values{}
	if start > 0 {
		q.Set("start", itoa(start))
	}
	if limit > 0 {
		q.Set("limit", itoa(limit))
	}
	var rows []struct {
		N int    `json:"n"`
		T string `json:"t"`
	}
	if err := c.get(ctx, taskPath(node, upid)+"/log", q, &rows); err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, r.T)
	}
	return lines, nil
}

// taskPath 任务资源路径（upid 路径段转义——UPID 含冒号）。
func taskPath(node, upid string) string {
	return "/nodes/" + url.PathEscape(node) + "/tasks/" + url.PathEscape(upid)
}
