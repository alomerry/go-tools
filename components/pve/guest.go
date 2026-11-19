package pve

import (
	"context"
	"errors"
	"fmt"
	"net/url"
)

// GuestType guest 类型：VM = qemu，容器（CT）= lxc。PVE 路由按该词分支
// （/nodes/{node}/qemu/... 与 /nodes/{node}/lxc/...）。
type GuestType string

const (
	// TypeQemu 虚拟机。
	TypeQemu GuestType = "qemu"
	// TypeLxc LXC 容器。
	TypeLxc GuestType = "lxc"
)

// Validate 白名单校验。
func (t GuestType) Validate() error {
	switch t {
	case TypeQemu, TypeLxc:
		return nil
	}
	return fmt.Errorf("pve: invalid guest type %q", string(t))
}

// apiSeg guest 类型 → 路由段（已 Validate 后调用）。
func (t GuestType) apiSeg() string { return string(t) }

// Guest guest 监控概要。cluster/resources、/nodes/{node}/{qemu,lxc} 列表与
// /status/current 三个来源的字段并集（缺失字段保持零值）。
type Guest struct {
	// VMID guest id（PVE 集群内唯一，100 起）。
	VMID int `json:"vmid"`
	// Name qemu 的 name / lxc 的 hostname。
	Name string `json:"name"`
	// Node 所在节点（cluster/resources 返回）。
	Node string `json:"node"`
	// Type guest 类型（qemu|lxc）。cluster/resources 回传；/status/current 无
	// 此键（零值），由 GetGuestStatus 按请求补齐。
	Type GuestType `json:"type"`
	// Status running | stopped | paused（/status/current 还可能 satuscrub 等过渡态）。
	Status string `json:"status"`
	// Template 是否模板。
	Template Bool `json:"template"`
	// CPU CPU 使用率（0..1）。
	CPU Number `json:"cpu"`
	// MaxCPU 分配的 vCPU 核数。
	MaxCPU Number `json:"maxcpu"`
	// Mem / MaxMem 内存使用 / 分配（字节）。
	Mem    Number `json:"mem"`
	MaxMem Number `json:"maxmem"`
	// Disk / MaxDisk 磁盘使用 / 分配（字节，thin provisioning 下为实际用量）。
	Disk    Number `json:"disk"`
	MaxDisk Number `json:"maxdisk"`
	// NetIn / NetOut 累计网络吞吐（字节，自启动以来）。
	NetIn  Number `json:"netin"`
	NetOut Number `json:"netout"`
	// Uptime 运行秒数（stopped 为 0）。
	Uptime Number `json:"uptime"`
	// Tags 逗号分隔标签。
	Tags string `json:"tags"`
	// Pool 资源池（cluster/resources 返回）。
	Pool string `json:"pool"`
	// QMPStatus qemu qmp 状态（仅 /status/current；lxc 无）。
	QMPStatus string `json:"qmpstatus"`
	// Agent qemu guest-agent 是否在线（仅 /status/current；lxc 无）。
	Agent Bool `json:"agent"`
}

// ListClusterGuests 全集群 guest 概要（GET /cluster/resources?type=vm，
// 含 qemu+lxc 与各自所在节点）。单请求拿到全部 VM/CT，监控总览的唯一入口
// （按节点/类型过滤在调用方内存中做）。
func (c *Client) ListClusterGuests(ctx context.Context) ([]Guest, error) {
	q := url.Values{"type": []string{"vm"}}
	var guests []Guest
	if err := c.get(ctx, "/cluster/resources", q, &guests); err != nil {
		return nil, err
	}
	return guests, nil
}

// GetGuestStatus 单 guest 实时状态（GET /nodes/{node}/{qemu|lxc}/{vmid}/status/current）。
// 实时值（CPU/内存/网络）直拉 PVE，无缓存。
func (c *Client) GetGuestStatus(ctx context.Context, node string, t GuestType, vmid int) (*Guest, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return nil, err
	}
	var g Guest
	if err := c.get(ctx, guestPath(node, t, vmid)+"/status/current", nil, &g); err != nil {
		return nil, err
	}
	g.Type = t
	g.Node = node
	g.VMID = vmid
	return &g, nil
}

// GetGuestRrdData guest 历史监控曲线
// （GET /nodes/{node}/{qemu|lxc}/{vmid}/rrddata?timeframe=...）。
func (c *Client) GetGuestRrdData(ctx context.Context, node string, t GuestType, vmid int, tf Timeframe) ([]RrdPoint, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return nil, err
	}
	if err := tf.Validate(); err != nil {
		return nil, err
	}
	q := url.Values{"timeframe": []string{string(tf)}}
	var rows []map[string]any
	if err := c.get(ctx, guestPath(node, t, vmid)+"/rrddata", q, &rows); err != nil {
		return nil, err
	}
	return decodeRrdPoints(rows), nil
}

// guestPath 拼装 guest 资源路径（node/snapname 等路径段经 PathEscape）。
func guestPath(node string, t GuestType, vmid int) string {
	return "/nodes/" + url.PathEscape(node) + "/" + t.apiSeg() + "/" + itoa(vmid)
}

// validateGuestSelector guest 三元组校验（node 非空、type 白名单、vmid 合法）。
func validateGuestSelector(node string, t GuestType, vmid int) error {
	if node == "" {
		return errors.New("pve: node is required")
	}
	if err := t.Validate(); err != nil {
		return err
	}
	if vmid < 100 || vmid > 999999999 {
		return fmt.Errorf("pve: invalid vmid %d", vmid)
	}
	return nil
}
