package pve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestCreateTypedWinsOverExtra typed 优先契约钉死：Extra 与 typed 字段同名时
// typed 必须胜出（mergeExtra 先入、typed 后写覆盖；归一顺序颠倒会让
// extra={"vmid":"999"} 之类把请求改道到别的 guest）。qemu/lxc 双形态分别验证
// vmid + 一个敏感字段（cipassword/password）+ 一个 typed int（cores）。
func TestCreateTypedWinsOverExtra(t *testing.T) {
	tests := []struct {
		name      string
		guestType GuestType
		run       func(c *Client) error
	}{
		{
			name:      "qemu",
			guestType: TypeQemu,
			run: func(c *Client) error {
				_, err := c.CreateQemu(context.Background(), "pve", CreateQemuOptions{
					VMID: 100, Cores: 4, CIPassword: "typed-pw",
					Extra: map[string]string{
						"vmid":       "999",
						"cores":      "64",
						"cipassword": "extra-pw",
						"custom1":    "passthrough", // 非 typed 键照常透传
					},
				})
				return err
			},
		},
		{
			name:      "lxc",
			guestType: TypeLxc,
			run: func(c *Client) error {
				_, err := c.CreateLxc(context.Background(), "pve", CreateLxcOptions{
					VMID: 101, OSTemplate: "local:vztmpl/debian-12.tar.zst",
					RootFS: "local-lvm:8", Cores: 2, Password: "typed-pw",
					Extra: map[string]string{
						"vmid":     "999",
						"cores":    "64",
						"password": "extra-pw",
					},
				})
				return err
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch tc.guestType {
				case TypeQemu:
					if got := r.PostFormValue("vmid"); got != "100" {
						t.Errorf("qemu vmid = %q, want 100 (typed wins)", got)
					}
					if got := r.PostFormValue("cores"); got != "4" {
						t.Errorf("qemu cores = %q, want 4 (typed wins)", got)
					}
					if got := r.PostFormValue("cipassword"); got != "typed-pw" {
						t.Errorf("qemu cipassword = %q, want typed-pw", got)
					}
					if got := r.PostFormValue("custom1"); got != "passthrough" {
						t.Errorf("qemu custom1 = %q, want passthrough", got)
					}
				case TypeLxc:
					if got := r.PostFormValue("vmid"); got != "101" {
						t.Errorf("lxc vmid = %q, want 101 (typed wins)", got)
					}
					if got := r.PostFormValue("cores"); got != "2" {
						t.Errorf("lxc cores = %q, want 2 (typed wins)", got)
					}
					if got := r.PostFormValue("password"); got != "typed-pw" {
						t.Errorf("lxc password = %q, want typed-pw", got)
					}
				}
				_, _ = w.Write([]byte(`{"data":"UPID:pve:1:0:1:x:100:root@pam:"}`))
			}))
			if err := tc.run(c); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		})
	}
}

// TestApplyBusParamWhitelist Disk/Net "key=value" 简写的键名必须落在设备槽位
// 白名单内：vmid/cores 等 typed 键直接报错（防覆盖 typed 不变量），设备键与
// 省略总线的简写形态照常归一。
func TestApplyBusParamWhitelist(t *testing.T) {
	tests := []struct {
		name       string
		defaultKey string
		in         string
		wantOK     bool
		wantKey    string
		wantVal    string
	}{
		{"empty", "scsi0", "", true, "", ""},
		{"shorthand disk", "scsi0", "local-lvm:32", true, "scsi0", "local-lvm:32"},
		{"shorthand net", "net0", "virtio,bridge=vmbr0", true, "net0", "virtio,bridge=vmbr0"},
		{"full net0", "net0", "net0=virtio,bridge=vmbr0", true, "net0", "virtio,bridge=vmbr0"},
		{"full scsi0", "scsi0", "scsi0=local-lvm:32,ssd=1", true, "scsi0", "local-lvm:32,ssd=1"},
		{"extra device sata0", "scsi0", "sata0=local:8", true, "sata0", "local:8"},
		{"extra device virtio1", "scsi0", "virtio1=local:8", true, "virtio1", "local:8"},
		{"extra device efidisk0", "scsi0", "efidisk0=local-lvm:1", true, "efidisk0", "local-lvm:1"},
		{"typed vmid hijack", "net0", "vmid=888", false, "", ""},
		{"typed cores hijack", "net0", "cores=4", false, "", ""},
		{"typed memory hijack", "net0", "memory=999", false, "", ""},
		{"typed start hijack", "net0", "start=1", false, "", ""},
		{"non-device key", "net0", "description=hi", false, "", ""},
		{"arbitrary key", "net0", "evil=boom", false, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			err := applyBusParam(form, tc.defaultKey, tc.in)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("applyBusParam(%q): %v", tc.in, err)
				}
				if tc.wantKey != "" && form.Get(tc.wantKey) != tc.wantVal {
					t.Fatalf("form %s = %q, want %q", tc.wantKey, form.Get(tc.wantKey), tc.wantVal)
				}
				return
			}
			if err == nil {
				t.Fatalf("applyBusParam(%q) should be rejected", tc.in)
			}
			if len(form) != 0 {
				t.Fatalf("rejected input must not touch form, got %v", form)
			}
		})
	}
}

// TestCreateRejectsTypedBusKey 请求级钉死：Disk/Net 携带 typed 键时 Create
// 直接报错且请求绝不发出（服务端 handler 零命中）。
func TestCreateRejectsTypedBusKey(t *testing.T) {
	var hits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":"UPID:pve:1:0:1:x:100:root@pam:"}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(WithEndpoint(srv.URL), WithToken("root@pam!t=s"), WithInsecureSkipVerify())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err = c.CreateQemu(context.Background(), "pve", CreateQemuOptions{VMID: 100, Disk: "vmid=888"}); err == nil || !strings.Contains(err.Error(), "vmid") {
		t.Fatalf("qemu disk typed-key hijack should error, got %v", err)
	}
	if _, err = c.CreateQemu(context.Background(), "pve", CreateQemuOptions{VMID: 100, Net: "cores=4"}); err == nil || !strings.Contains(err.Error(), "cores") {
		t.Fatalf("qemu net typed-key hijack should error, got %v", err)
	}
	if _, err = c.CreateLxc(context.Background(), "pve", CreateLxcOptions{VMID: 101, OSTemplate: "t", RootFS: "local-lvm:8", Net: "vmid=999"}); err == nil || !strings.Contains(err.Error(), "vmid") {
		t.Fatalf("lxc net typed-key hijack should error, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("rejected requests must never reach the server, hits = %d", hits)
	}
}

// TestExtractErrorMessageDeterministicOrder extractErrorMessage 的 {"errors"}
// 拼装必须键序确定（map 无序遍历会让同一错误体文案顺序漂移）。
func TestExtractErrorMessageDeterministicOrder(t *testing.T) {
	body := []byte(`{"errors":{"zz":"last","aa":"first","mm":"mid","bb":"second"}}`)
	const want = `aa: first; bb: second; mm: mid; zz: last`
	for i := 0; i < 20; i++ {
		if got := extractErrorMessage(body); got != want {
			t.Fatalf("extractErrorMessage = %q, want %q (iteration %d)", got, want, i)
		}
	}
}
