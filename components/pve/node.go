package pve

import (
	"context"
	"errors"
	"fmt"
	"net/url"
)

// Node /nodes 列表项（监控概要）。
type Node struct {
	// Node 节点名（hostname）。
	Node string `json:"node"`
	// Status online | offline。
	Status string `json:"status"`
	// Level 订阅级别（c/b/s，无订阅为空）。
	Level string `json:"level"`
	// CPU CPU 使用率（0..1，multi-core 汇总）。
	CPU Number `json:"cpu"`
	// MaxCPU 逻辑核数。
	MaxCPU Number `json:"maxcpu"`
	// Mem / MaxMem 内存使用量 / 总量（字节）。
	Mem    Number `json:"mem"`
	MaxMem Number `json:"maxmem"`
	// Disk / MaxDisk 根文件系统用量 / 总量（字节）。
	Disk    Number `json:"disk"`
	MaxDisk Number `json:"maxdisk"`
	// Uptime 运行秒数。
	Uptime Number `json:"uptime"`
}

// CPUInfo /nodes/{node}/status 的 cpuinfo 子对象。
type CPUInfo struct {
	Cores   Number `json:"cores"`
	CPUs    Number `json:"cpus"`
	Sockets Number `json:"sockets"`
	Model   string `json:"model"`
}

// MemoryInfo /nodes/{node}/status 的 memory/swap/rootfs 子对象（字节）。
type MemoryInfo struct {
	Total Number `json:"total"`
	Used  Number `json:"used"`
	Free  Number `json:"free"`
}

// NodeStatus /nodes/{node}/status 节点详情（pve 版本/负载/内存细分等，
// 供节点详情页展示；列表页监控概要用 Node 即可）。
type NodeStatus struct {
	PVEVersion string     `json:"pveversion"`
	KVersion   string     `json:"kversion"`
	BootMode   string     `json:"boot-mode"`
	Uptime     Number     `json:"uptime"`
	LoadAvg    []string   `json:"loadavg"`
	CPU        Number     `json:"cpu"`
	Wait       Number     `json:"wait"` // io wait（0..1）
	CPUInfo    CPUInfo    `json:"cpuinfo"`
	Memory     MemoryInfo `json:"memory"`
	Swap       MemoryInfo `json:"swap"`
	RootFS     MemoryInfo `json:"rootfs"`
	Ksm        KsmInfo    `json:"ksm"` // KSM 共享内存（字节）
}

// KsmInfo /nodes/{node}/status 的 ksm 子对象。
type KsmInfo struct {
	Shared Number `json:"shared"`
}

// ListNodes 列出全部节点与监控概要（GET /nodes）。单机部署返回一个元素。
func (c *Client) ListNodes(ctx context.Context) ([]Node, error) {
	var nodes []Node
	if err := c.get(ctx, "/nodes", nil, &nodes); err != nil {
		return nil, err
	}
	return nodes, nil
}

// GetNodeStatus 读取单节点详情（GET /nodes/{node}/status）。
func (c *Client) GetNodeStatus(ctx context.Context, node string) (*NodeStatus, error) {
	if node == "" {
		return nil, errors.New("pve: node is required")
	}
	var s NodeStatus
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/status", nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Timeframe rrddata 时间窗（PVE 原生枚举）。分辨率由 PVE 决定：
// hour(1min)/day、week、month、year（随窗口自动降采样）。
type Timeframe string

const (
	TimeframeHour  Timeframe = "hour"
	TimeframeDay   Timeframe = "day"
	TimeframeWeek  Timeframe = "week"
	TimeframeMonth Timeframe = "month"
	TimeframeYear  Timeframe = "year"
)

// Validate 白名单校验（timeframe 会拼进查询串，显式白名单防注入）。
func (t Timeframe) Validate() error {
	switch t {
	case TimeframeHour, TimeframeDay, TimeframeWeek, TimeframeMonth, TimeframeYear:
		return nil
	}
	return fmt.Errorf("pve: invalid timeframe %q", string(t))
}

// RrdPoint rrddata 单个采样点。PVE 每行只携带非零/有值的指标键（缺键 = 该窗
// 无数据，前端断线渲染），因此建模为 time + 任意指标键值表（cpu、mem、netin、
// netout、diskread、diskwrite、maxmem 等），键集随接口/版本浮动，不逐一枚举。
type RrdPoint struct {
	// Time Unix 秒。
	Time int64 `json:"time"`
	// Values 指标名 → 数值。null 值的键被丢弃。
	Values map[string]float64 `json:"values"`
}

// ListNodeRrdData 节点历史监控曲线（GET /nodes/{node}/rrddata?timeframe=...，
// cf 固定 AVERAGE）。
func (c *Client) ListNodeRrdData(ctx context.Context, node string, tf Timeframe) ([]RrdPoint, error) {
	if node == "" {
		return nil, errors.New("pve: node is required")
	}
	if err := tf.Validate(); err != nil {
		return nil, err
	}
	q := url.Values{"timeframe": []string{string(tf)}}
	var rows []map[string]any
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/rrddata", q, &rows); err != nil {
		return nil, err
	}
	return decodeRrdPoints(rows), nil
}

// decodeRrdPoints 把 rrddata 原始行归一为 RrdPoint：数值键收进 Values
// （json.Decoder 对 any 的 number 落 float64），null/非数值键丢弃，time 取整。
func decodeRrdPoints(rows []map[string]any) []RrdPoint {
	points := make([]RrdPoint, 0, len(rows))
	for _, row := range rows {
		p := RrdPoint{Values: map[string]float64{}}
		for k, v := range row {
			f, ok := v.(float64)
			if !ok {
				continue
			}
			if k == "time" {
				p.Time = int64(f)
				continue
			}
			p.Values[k] = f
		}
		points = append(points, p)
	}
	return points
}
