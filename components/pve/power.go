package pve

import (
	"context"
	"fmt"
	"net/url"
)

// PowerAction 电源动作（PVE 原生动作词，同时是路由段）。
type PowerAction string

const (
	// PowerStart 开机。
	PowerStart PowerAction = "start"
	// PowerStop 强制断电（直接 kill，不走 guest 内关机流程）。
	PowerStop PowerAction = "stop"
	// PowerShutdown 优雅关机：qemu 走 ACPI（需 guest 内配合），lxc 走容器
	// 内 init 关机；PVE 不会超时后自动转 stop（需调用方自行决策强杀）。
	PowerShutdown PowerAction = "shutdown"
	// PowerReboot 重启（qemu ACPI 重启 / lxc 容器重启）。
	PowerReboot PowerAction = "reboot"
)

// Validate 白名单校验（action 拼路由，必须显式白名单）。
func (a PowerAction) Validate() error {
	switch a {
	case PowerStart, PowerStop, PowerShutdown, PowerReboot:
		return nil
	}
	return fmt.Errorf("pve: invalid power action %q", string(a))
}

// PowerGuest 对 VM/CT 执行电源操作，返回 PVE 异步任务 UPID。
//
// timeoutSeconds 仅 shutdown/stop/reboot 生效（>0 时下发 timeout 参数），
// 单位秒；start 忽略。动作请求本身立即返回，执行结果经 GetTaskStatus 轮询。
// 注意 PVE 对已处于目标态的 guest（如 start 运行中的 VM）直接报错，幂等
// 语义由调用方处理。
func (c *Client) PowerGuest(ctx context.Context, node string, t GuestType, vmid int, action PowerAction, timeoutSeconds int) (string, error) {
	if err := validateGuestSelector(node, t, vmid); err != nil {
		return "", err
	}
	if err := action.Validate(); err != nil {
		return "", err
	}
	var form url.Values
	if timeoutSeconds > 0 && action != PowerStart {
		form = url.Values{"timeout": []string{itoa(timeoutSeconds)}}
	}
	return c.postUPID(ctx, guestPath(node, t, vmid)+"/status/"+string(action), form)
}
