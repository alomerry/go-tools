package pve

import (
	"context"
	"errors"
	"net/url"
	"regexp"
)

// Snapshot 快照元数据。PVE 会返回一个名为 "current" 的伪快照（当前状态，
// 不可回滚/删除），由调用方过滤或特殊渲染。
type Snapshot struct {
	// Name 快照名（"current" 为伪快照）。
	Name string `json:"name"`
	// Description 描述。
	Description string `json:"description"`
	// SnapTime 创建时间（Unix 秒；"current" 无此字段为 0）。
	SnapTime Number `json:"snaptime"`
	// VMState 是否含内存快照。
	VMState Bool `json:"vmstate"`
	// Parent 父快照名（快照树）。
	Parent string `json:"parent"`
}

// snapnameRe PVE 快照名规则：字母开头，含字母/数字/下划线/点/连字符。
// PVE 侧也有同样校验，这里前置校验既防止路径注入，也让错误在提交前暴露。
var snapnameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-]{0,63}$`)

// validateSnapname 快照名前置校验。
func validateSnapname(name string) error {
	if !snapnameRe.MatchString(name) {
		return errors.New("pve: invalid snapshot name (letters start, alnum/_/./-, max 64)")
	}
	return nil
}

// ListSnapshots 快照列表（GET /nodes/{node}/{qemu|lxc}/{vmid}/snapshot）。
// 含 "current" 伪快照。
func (c *Client) ListSnapshots(ctx context.Context, node string, t GuestType, vmid int) ([]Snapshot, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return nil, err
	}
	var snaps []Snapshot
	if err := c.get(ctx, guestPath(node, t, vmid)+"/snapshot", nil, &snaps); err != nil {
		return nil, err
	}
	return snaps, nil
}

// CreateSnapshot 创建快照，返回异步任务 UPID。
//
// includeMemory 仅 qemu 生效（PVE vmstate 参数：含内存的快照回滚后恢复运行
// 状态；需要足够存储，且 guests 通常需先停机或支持在线内存快照）；
// lxc 忽略该参数。description 可为空。
func (c *Client) CreateSnapshot(ctx context.Context, node string, t GuestType, vmid int, snapname, description string, includeMemory bool) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	if err := validateSnapname(snapname); err != nil {
		return "", err
	}
	form := url.Values{
		"snapname":    []string{snapname},
		"description": []string{description},
	}
	if includeMemory && t == TypeQemu {
		form.Set("vmstate", "1")
	}
	return c.postUPID(ctx, guestPath(node, t, vmid)+"/snapshot", form)
}

// RollbackSnapshot 回滚快照，返回异步任务 UPID。运行中的 guest 回滚后通常
// 处于停机态（qemu 回滚会先停机），由 PVE 任务流程处理。
func (c *Client) RollbackSnapshot(ctx context.Context, node string, t GuestType, vmid int, snapname string) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	if err := validateSnapname(snapname); err != nil {
		return "", err
	}
	// PVE 端点历史拼写为 roll_back（vzdump/快照路由的特例）。
	return c.postUPID(ctx, guestPath(node, t, vmid)+"/snapshot/"+url.PathEscape(snapname)+"/roll_back", nil)
}

// DeleteSnapshot 删除快照，返回异步任务 UPID。"current" 伪快照不可删
// （PVE 会拒绝，这里也前置拒绝）。
func (c *Client) DeleteSnapshot(ctx context.Context, node string, t GuestType, vmid int, snapname string) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	if snapname == "current" {
		return "", errors.New(`pve: snapshot "current" cannot be deleted`)
	}
	if err := validateSnapname(snapname); err != nil {
		return "", err
	}
	return c.deleteUPID(ctx, guestPath(node, t, vmid)+"/snapshot/"+url.PathEscape(snapname), nil)
}
