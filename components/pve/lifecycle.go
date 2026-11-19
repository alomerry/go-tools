package pve

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// CreateQemuOptions 创建 VM（qemu）参数。typed 字段覆盖高频项，其余 PVE
// 原生参数（net1..net3、scsi1、serial0、vga、hostpci0、efidisk0 等全部长尾）
// 经 Extra 原样透传——typed 与 Extra 同名时 typed 优先（防意外覆盖语义）。
type CreateQemuOptions struct {
	// VMID guest id（必填，>=100）。
	VMID int
	// Name 虚机名（DNS 兼容名）。
	Name string
	// Cores vCPU 核数。
	Cores int
	// Sockets CPU 插槽数。
	Sockets int
	// MemoryMB 内存（MiB）。
	MemoryMB int
	// OSType 客户机类型（l26/win10/win11/...），见 PVE ostype 枚举。
	OSType string
	// BIOS seabios（缺省）| ovmf。
	BIOS string
	// Machine 机型 q35 | pc（i440fx）；可带版本号（q35）。
	Machine string
	// Agent qemu-guest-agent 开关。
	Agent bool
	// Disk 主磁盘配置：完整键值形如 "scsi0=local-lvm:32,ssd=1"，或省略总线
	// 写 "local-lvm:32"（默认挂 ide0——显式写 scsi0 更可控，建议带总线）。
	// 显式键名限设备槽位白名单（netX/scsiX/sataX/ideX/virtioX/efidiskX/
	// tpmstateX/hostpciX/serialX/usbX），其余键（含 vmid/cores 等 typed 键）
	// 直接报错——typed 优先不变量不允许经 "key=value" 简写绕过。
	Disk string
	// Net 网卡配置：完整键值形如 "net0=virtio,bridge=vmbr0"；简写形态（不带
	// "netX=" 前缀，如 "virtio,bridge=vmbr0"）仅当首段不含 '=' 时支持（落到
	// net0）。含 "name=" 子键的值必须带 net0= 前缀。显式键名同 Disk 限设备
	// 槽位白名单（"vmid=888" 之类非设备键直接报错）。
	Net string
	// Onboot 随节点开机自启。
	Onboot bool
	// Start 创建后立即启动（PVE start 参数）。
	Start bool
	// Tags 逗号分隔标签。
	Tags string
	// Description 描述。
	Description string
	// CIUser cloud-init 用户（需镜像支持 cloud-init）。
	CIUser string
	// CIPassword cloud-init 密码（敏感：仅经 TLS 通道传输，不落日志）。
	CIPassword string
	// SSHKeys cloud-init 注入的 SSH 公钥（逗号分隔单行）。
	SSHKeys string
	// IPConfig0 cloud-init ipconfig0（如 "ip=dhcp" 或 "ip=10.0.0.5/24,gw=10.0.0.1"）。
	IPConfig0 string
	// Extra 其余 PVE 原生参数（key 与 PVE API 参数名一致）。
	Extra map[string]string
}

// CreateQemu 创建 VM（POST /nodes/{node}/qemu），返回异步任务 UPID。
func (c *Client) CreateQemu(ctx context.Context, node string, opts CreateQemuOptions) (string, error) {
	if node == "" {
		return "", errors.New("pve: node is required")
	}
	if err := validateVMID(opts.VMID); err != nil {
		return "", err
	}
	form := url.Values{}
	mergeExtra(form, opts.Extra)
	setIfNotNil(form, map[string]string{
		"vmid":        itoa(opts.VMID),
		"name":        opts.Name,
		"ostype":      opts.OSType,
		"bios":        opts.BIOS,
		"machine":     opts.Machine,
		"tags":        opts.Tags,
		"description": opts.Description,
		"ciuser":      opts.CIUser,
		"cipassword":  opts.CIPassword,
		"sshkeys":     opts.SSHKeys,
		"ipconfig0":   opts.IPConfig0,
	})
	setPositiveInts(form, map[string]int{
		"cores":   opts.Cores,
		"sockets": opts.Sockets,
		"memory":  opts.MemoryMB,
	})
	setBoolIfTrue(form, map[string]bool{
		"agent":  opts.Agent,
		"onboot": opts.Onboot,
		"start":  opts.Start,
	})
	if err := applyBusParam(form, "net0", opts.Net); err != nil {
		return "", err
	}
	if err := applyBusParam(form, "scsi0", opts.Disk); err != nil {
		return "", err
	}
	return c.postUPID(ctx, "/nodes/"+url.PathEscape(node)+"/qemu", form)
}

// CreateLxcOptions 创建容器（lxc）参数。扩展位同 CreateQemuOptions.Extra。
type CreateLxcOptions struct {
	// VMID guest id（必填，>=100）。
	VMID int
	// Hostname 容器主机名。
	Hostname string
	// OSTemplate 模板卷 id（必填，如 "local:vztmpl/debian-12-standard_12.2-1_amd64.tar.zst"）。
	OSTemplate string
	// Password root 密码（与 SSHKeys 至少其一，由 PVE 校验；敏感：仅经 TLS 通道）。
	Password string
	// Cores CPU 核数。
	Cores int
	// MemoryMB 内存（MiB）。
	MemoryMB int
	// SwapMB swap（MiB）。
	SwapMB int
	// RootFS 根文件系统（必填，如 "local-lvm:8" = local-lvm 卷 8GiB）。
	RootFS string
	// Net 网卡配置：必须为完整键值形态（如 "net0=name=eth0,bridge=vmbr0,ip=dhcp"）；
	// 值内含 "name=" 子键，无法省略 net0= 前缀判别。显式键名限设备槽位白名单
	// （同 CreateQemuOptions.Disk），typed 键报错。
	Net string
	// Unprivileged 非特权容器（推荐）。
	Unprivileged bool
	// Features 特性串（如 "nesting=1"）。
	Features string
	// Onboot / Start / Tags / Description 同 qemu。
	Onboot      bool
	Start       bool
	Tags        string
	Description string
	// SSHKeys root 公钥（换行分隔）。
	SSHKeys string
	// Extra 其余 PVE 原生参数。
	Extra map[string]string
}

// CreateLxc 创建容器（POST /nodes/{node}/lxc），返回异步任务 UPID。
func (c *Client) CreateLxc(ctx context.Context, node string, opts CreateLxcOptions) (string, error) {
	if node == "" {
		return "", errors.New("pve: node is required")
	}
	if err := validateVMID(opts.VMID); err != nil {
		return "", err
	}
	if strings.TrimSpace(opts.OSTemplate) == "" {
		return "", errors.New("pve: ostemplate is required")
	}
	if strings.TrimSpace(opts.RootFS) == "" {
		return "", errors.New("pve: rootfs is required")
	}
	// 与 CreateQemu 同款顺序：extra 先入、typed 后写覆盖（typed 优先）。
	form := url.Values{}
	mergeExtra(form, opts.Extra)
	form.Set("vmid", itoa(opts.VMID))
	form.Set("ostemplate", opts.OSTemplate)
	form.Set("rootfs", opts.RootFS)
	setIfNotNil(form, map[string]string{
		"hostname":    opts.Hostname,
		"password":    opts.Password,
		"features":    opts.Features,
		"tags":        opts.Tags,
		"description": opts.Description,
		"sshkeys":     opts.SSHKeys,
	})
	setPositiveInts(form, map[string]int{
		"cores":  opts.Cores,
		"memory": opts.MemoryMB,
		"swap":   opts.SwapMB,
	})
	setBoolIfTrue(form, map[string]bool{
		"unprivileged": opts.Unprivileged,
		"onboot":       opts.Onboot,
		"start":        opts.Start,
	})
	if err := applyBusParam(form, "net0", opts.Net); err != nil {
		return "", err
	}
	return c.postUPID(ctx, "/nodes/"+url.PathEscape(node)+"/lxc", form)
}

// DeleteGuestOptions 删除 VM/CT 选项。
type DeleteGuestOptions struct {
	// Purge 连带清理备份任务/HA 配置引用。
	Purge bool
	// DestroyUnreferencedDisks 清理未引用磁盘（仅 qemu）。
	DestroyUnreferencedDisks bool
	// Force 强制删除（仅 lxc，绕过部分挂载检查）。
	Force bool
}

// DeleteGuest 删除 VM/CT（DELETE /nodes/{node}/{qemu|lxc}/{vmid}），返回
// 异步任务 UPID。破坏性操作，PVE 侧对运行中 guest 直接拒绝（需先 stop）。
func (c *Client) DeleteGuest(ctx context.Context, node string, t GuestType, vmid int, opts DeleteGuestOptions) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	q := url.Values{}
	if opts.Purge {
		q.Set("purge", "1")
	}
	if opts.DestroyUnreferencedDisks && t == TypeQemu {
		q.Set("destroy-unreferenced-disks", "1")
	}
	if opts.Force && t == TypeLxc {
		q.Set("force", "1")
	}
	return c.deleteUPID(ctx, guestPath(node, t, vmid), q)
}

// MigrateOptions 迁移选项。
type MigrateOptions struct {
	// Online 在线迁移（仅 qemu，运行中不停机）。
	Online bool
	// WithLocalDisks 迁移本地磁盘（仅 qemu）。
	WithLocalDisks bool
}

// MigrateGuest 迁移 VM/CT 到目标节点（POST /nodes/{node}/{qemu|lxc}/{vmid}/migrate），
// 返回异步任务 UPID。单节点部署无迁移目标，PVE 会拒绝（接口保留给多节点扩展）。
func (c *Client) MigrateGuest(ctx context.Context, node string, t GuestType, vmid int, target string, opts MigrateOptions) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	if strings.TrimSpace(target) == "" {
		return "", errors.New("pve: target node is required")
	}
	if target == node {
		return "", fmt.Errorf("pve: target node equals source node %q", node)
	}
	form := url.Values{"target": []string{target}}
	switch t {
	case TypeQemu:
		if opts.Online {
			form.Set("online", "1")
		}
		if opts.WithLocalDisks {
			form.Set("with-local-disks", "1")
		}
	case TypeLxc:
		// lxc migrate 无 online/with-local-disks 参数（restart 模式经 Extra 扩展）。
	}
	return c.postUPID(ctx, guestPath(node, t, vmid)+"/migrate", form)
}

// validateVMID guest id 合法性（PVE 约定 >=100；上限同官方 999999999）。
func validateVMID(vmid int) error {
	if vmid < 100 || vmid > 999999999 {
		return fmt.Errorf("pve: invalid vmid %d", vmid)
	}
	return nil
}

// mergeExtra 把 Extra 并进表单（调用方后续 set 同名键即实现 typed 优先）。
func mergeExtra(form url.Values, extra map[string]string) {
	for k, v := range extra {
		if k == "" {
			continue
		}
		form.Set(k, v)
	}
}

// setIfNotNil 批量 set 非空字符串参数（空串 = 不下发，避免覆盖 PVE 缺省）。
func setIfNotNil(form url.Values, kv map[string]string) {
	for k, v := range kv {
		if v == "" {
			continue
		}
		form.Set(k, v)
	}
}

// setPositiveInts 批量 set 正整数参数（0/负数不下发）。
func setPositiveInts(form url.Values, kv map[string]int) {
	for k, v := range kv {
		if v <= 0 {
			continue
		}
		form.Set(k, itoa(v))
	}
}

// setBoolIfTrue 批量 set 布尔开关（false 不下发 = PVE 缺省）。
func setBoolIfTrue(form url.Values, kv map[string]bool) {
	for k, v := range kv {
		if v {
			form.Set(k, "1")
		}
	}
}

// busKeyRe 挂载类参数显式键名白名单：仅允许 PVE 设备槽位键（netX/scsiX/
// sataX/ideX/virtioX/efidiskX/tpmstateX/hostpciX/serialX/usbX）。Disk/Net 的
// "key=value" 简写不允许落在设备槽位之外的任何键上——否则可覆盖 vmid/cores/
// memory 等 typed 键（执行于 typed set 之后），破坏 typed 优先不变量。
var busKeyRe = regexp.MustCompile(`^(net|scsi|sata|ide|virtio|efidisk|tpmstate|hostpci|serial|usb)[0-9]+$`)

// applyBusParam 挂载类参数归一："key=value" 形态（key 不含逗号，如
// "scsi0=local-lvm:32"）按完整键值使用，键名经设备槽位白名单校验（typed 键
// 等非设备键返回错误，不发请求）；简写形态（如 "local-lvm:32" /
// "virtio,bridge=vmbr0"，'=' 前段含逗号或无 '='）落到 defaultKey。
func applyBusParam(form url.Values, defaultKey, v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	idx := strings.Index(v, "=")
	if idx > 0 && !strings.Contains(v[:idx], ",") {
		key := v[:idx]
		if !busKeyRe.MatchString(key) {
			return fmt.Errorf("pve: bus param key %q not allowed (want a device slot like net0/scsi0/sata0/...)", key)
		}
		form.Set(key, v[idx+1:])
		return nil
	}
	form.Set(defaultKey, v)
	return nil
}
