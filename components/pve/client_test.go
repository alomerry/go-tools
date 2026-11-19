package pve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// newTestClient 起一个 TLS httptest 服务器（自签证书，模拟 PVE），返回
// 指向它的 InsecureSkipVerify 客户端。handler 的所有断言在测试体内注册。
func newTestClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	c, err := NewClient(
		WithEndpoint(srv.URL),
		// 缺前缀短串自动补齐 PVEAPIToken=。
		WithToken("root@pam!homelab=uuid-secret"),
		WithInsecureSkipVerify(),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	want := "PVEAPIToken=root@pam!homelab=uuid-secret"
	if c.token != want {
		t.Fatalf("token prefix fill = %q, want %q", c.token, want)
	}
	return c
}

// jsonHandler 按 path 分发的最小 PVE 假服务：始终回 {"data": ...} 包裹。
type jsonHandler map[string]any

func (h jsonHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := h[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":{"path":"no such handler"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": body})
}

func TestNewClientValidation(t *testing.T) {
	if _, err := NewClient(); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("missing endpoint: want error mentioning endpoint, got %v", err)
	}
	if _, err := NewClient(WithEndpoint("https://1.2.3.4:8006")); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("missing token: want error mentioning token, got %v", err)
	}
	c, err := NewClient(WithEndpoint("https://1.2.3.4:8006/"), WithToken("PVEAPIToken=root@pam!x=y"))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.baseURL != "https://1.2.3.4:8006/api2/json" {
		t.Fatalf("baseURL normalization failed: %q", c.baseURL)
	}
	if c.token != "PVEAPIToken=root@pam!x=y" {
		t.Fatalf("full token should pass through, got %q", c.token)
	}
}

func TestAuthHeaderAndEnvelope(t *testing.T) {
	var gotAuth, gotAccept string
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		if r.URL.Path != "/api2/json/nodes" {
			t.Errorf("path = %s, want /api2/json/nodes", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
			{"node": "pve", "status": "online", "cpu": 0.12, "maxcpu": 4, "mem": "8589934592", "maxmem": 17179869184, "uptime": nil},
		}})
	}))

	nodes, err := c.ListNodes(context.Background())
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if gotAuth != "PVEAPIToken=root@pam!homelab=uuid-secret" {
		t.Fatalf("Authorization header = %q", gotAuth)
	}
	if gotAccept != "application/json" {
		t.Fatalf("Accept header = %q", gotAccept)
	}
	if len(nodes) != 1 || nodes[0].Node != "pve" || nodes[0].Status != "online" {
		t.Fatalf("nodes = %+v", nodes)
	}
	// Number 漂移：maxcpu 数字 / mem 字符串 / uptime null。
	n := nodes[0]
	if n.MaxCPU.Int64() != 4 || n.Mem.Int64() != 8589934592 || n.Uptime.Int64() != 0 {
		t.Fatalf("flexible numbers decoded wrong: %+v", n)
	}
}

func TestAPIErrorMapping(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/errors-structured":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errors":{"vmid":"value does not look like a valid VM ID"}}`))
		case "/api2/json/errors-plain":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`400 Parameter verification failed.`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := NewClient(WithEndpoint(srv.URL), WithToken("PVEAPIToken=root@pam!t=s"), WithInsecureSkipVerify())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	var nodes []Node
	// 404 无 errors 字段：整包按文本截断进 Message。
	err = c.get(context.Background(), "/no-such-path", nil, &nodes)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 || apiErr.Message == "" {
		t.Fatalf("want APIError 404 with text message, got %v", err)
	}

	// {"errors": {...}} 结构化错误：拼成 "key: value"。
	err = c.get(context.Background(), "/errors-structured", nil, &nodes)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 ||
		!strings.Contains(apiErr.Message, "vmid") || !strings.Contains(apiErr.Error(), "http 500") {
		t.Fatalf("structured error not extracted: %v", err)
	}

	// 非 JSON 文本错误：原文进 Message。
	err = c.get(context.Background(), "/errors-plain", nil, &nodes)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 ||
		!strings.Contains(apiErr.Message, "Parameter verification failed") {
		t.Fatalf("plain error not extracted: %v", err)
	}
}

func TestFlexibleNumberAndBool(t *testing.T) {
	type target struct {
		A Number `json:"a"`
		B Bool   `json:"b"`
		C Number `json:"c"`
	}
	cases := []struct {
		name string
		in   string
		want target
	}{
		{"number+1", `{"a":5,"b":1,"c":2.5}`, target{5, true, 2.5}},
		{"string forms", `{"a":"7","b":"0","c":"-3"}`, target{7, false, -3}},
		{"bool literals", `{"a":0,"b":true,"c":0}`, target{0, true, 0}},
		{"null and absent", `{"a":null}`, target{}},
		{"empty string", `{"a":"","b":""}`, target{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got target
			if err := json.Unmarshal([]byte(tc.in), &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.A.Float64() != tc.want.A.Float64() || got.B.B() != tc.want.B.B() || got.C.Int64() != tc.want.C.Int64() {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	for _, bad := range []string{`{"a":"abc"}`, `{"b":"yes"}`} {
		var got target
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Fatalf("invalid value %s should error", bad)
		}
	}
}

func TestPowerGuest(t *testing.T) {
	tests := []struct {
		name        string
		guestType   GuestType
		vmid        int
		action      PowerAction
		timeout     int
		wantPath    string
		wantTimeout string
	}{
		{"start", TypeQemu, 100, PowerStart, 0, "/api2/json/nodes/pve/qemu/100/status/start", ""},
		{"shutdown+timeout", TypeQemu, 100, PowerShutdown, 120, "/api2/json/nodes/pve/qemu/100/status/shutdown", "120"},
		{"stop lxc", TypeLxc, 101, PowerStop, 0, "/api2/json/nodes/pve/lxc/101/status/stop", ""},
		{"reboot lxc", TypeLxc, 101, PowerReboot, 30, "/api2/json/nodes/pve/lxc/101/status/reboot", "30"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != tc.wantPath {
					t.Errorf("got %s %s, want POST %s", r.Method, r.URL.Path, tc.wantPath)
				}
				if tc.wantTimeout == "" {
					if r.FormValue("timeout") != "" {
						t.Errorf("unexpected timeout param %q", r.FormValue("timeout"))
					}
				} else if r.FormValue("timeout") != tc.wantTimeout {
					t.Errorf("timeout = %q, want %q", r.FormValue("timeout"), tc.wantTimeout)
				}
				_, _ = w.Write([]byte(`{"data":"UPID:pve:0001:0:1700000000:qmdo:100:root@pam:"}`))
			}))

			upid, err := c.PowerGuest(context.Background(), "pve", tc.guestType, tc.vmid, tc.action, tc.timeout)
			if err != nil {
				t.Fatalf("PowerGuest: %v", err)
			}
			if !strings.HasPrefix(upid, "UPID:") {
				t.Fatalf("upid = %q", upid)
			}
		})
	}

	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	if _, err := c.PowerGuest(context.Background(), "pve", TypeQemu, 100, "rm -rf", 0); err == nil {
		t.Fatal("invalid action should be rejected")
	}
	if _, err := c.PowerGuest(context.Background(), "pve", "kvm", 100, PowerStart, 0); err == nil {
		t.Fatal("invalid guest type should be rejected")
	}
}

func TestSnapshots(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api2/json/nodes/pve/qemu/100/snapshot":
			_, _ = w.Write([]byte(`{"data":[
				{"name":"current","digest":"x"},
				{"name":"snap1","description":"d","snaptime":1700000000,"vmstate":1,"parent":null}
			]}`))
		case r.Method == "POST" && r.URL.Path == "/api2/json/nodes/pve/qemu/100/snapshot":
			if r.FormValue("snapname") != "snap2" || r.FormValue("vmstate") != "1" {
				t.Errorf("form = %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"data":"UPID:pve:0002:0:1700000001:vzsnap:100:root@pam:"}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/snapshot/snap1/roll_back"):
			_, _ = w.Write([]byte(`{"data":"UPID:pve:0003:0:1700000002:vzrollback:100:root@pam:"}`))
		case r.Method == "DELETE" && r.URL.Path == "/api2/json/nodes/pve/qemu/100/snapshot/snap1":
			_, _ = w.Write([]byte(`{"data":"UPID:pve:0004:0:1700000003:vzdel:100:root@pam:"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))

	snaps, err := c.ListSnapshots(context.Background(), "pve", TypeQemu, 100)
	if err != nil || len(snaps) != 2 || snaps[0].Name != "current" {
		t.Fatalf("ListSnapshots: %v %+v", err, snaps)
	}
	if !snaps[1].VMState.B() || snaps[1].SnapTime.Int64() != 1700000000 || snaps[1].Parent != "" {
		t.Fatalf("snapshot decode: %+v", snaps[1])
	}

	ctx := context.Background()
	if _, err = c.CreateSnapshot(ctx, "pve", TypeQemu, 100, "snap2", "desc", true); err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if _, err = c.RollbackSnapshot(ctx, "pve", TypeQemu, 100, "snap1"); err != nil {
		t.Fatalf("RollbackSnapshot: %v", err)
	}
	if _, err = c.DeleteSnapshot(ctx, "pve", TypeQemu, 100, "snap1"); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if _, err = c.DeleteSnapshot(ctx, "pve", TypeQemu, 100, "current"); err == nil {
		t.Fatal("deleting current should be rejected")
	}
	if _, err = c.CreateSnapshot(ctx, "pve", TypeQemu, 100, "1bad/slash", "", false); err == nil {
		t.Fatal("invalid snapname should be rejected")
	}
}

func TestCreateQemuForm(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api2/json/nodes/pve/qemu" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		want := map[string]string{
			"vmid": "100", "name": "demo", "cores": "2", "memory": "2048",
			"ostype": "l26", "agent": "1", "start": "1",
			"scsi0":     "local-lvm:32,ssd=1",
			"net0":      "virtio,bridge=vmbr0",
			"ipconfig0": "ip=dhcp",
			"custom1":   "typed-wins",
		}
		for k, v := range want {
			if got := r.PostFormValue(k); got != v {
				t.Errorf("form %s = %q, want %q (form: %v)", k, got, v, r.PostForm)
			}
		}
		if r.PostFormValue("sockets") != "" || r.PostFormValue("onboot") != "" || r.PostFormValue("cipassword") != "" {
			t.Error("zero/false/empty fields must not be sent")
		}
		_, _ = w.Write([]byte(`{"data":"UPID:pve:0005:0:1700000004:qmcreate:100:root@pam:"}`))
	}))

	_, err := c.CreateQemu(context.Background(), "pve", CreateQemuOptions{
		VMID: 100, Name: "demo", Cores: 2, MemoryMB: 2048, OSType: "l26",
		Agent: true, Start: true,
		Disk:      "scsi0=local-lvm:32,ssd=1",
		Net:       "virtio,bridge=vmbr0",
		IPConfig0: "ip=dhcp",
		Extra:     map[string]string{"custom1": "typed-wins"},
	})
	if err != nil {
		t.Fatalf("CreateQemu: %v", err)
	}
}

func TestCreateLxcForm(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api2/json/nodes/pve/lxc" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		want := map[string]string{
			"vmid": "101", "ostemplate": "local:vztmpl/debian-12.tar.zst",
			"rootfs": "local-lvm:8", "hostname": "ct1", "unprivileged": "1",
			"memory": "512", "swap": "512", "net0": "name=eth0,bridge=vmbr0,ip=dhcp",
		}
		for k, v := range want {
			if got := r.PostFormValue(k); got != v {
				t.Errorf("form %s = %q, want %q", k, got, v)
			}
		}
		_, _ = w.Write([]byte(`{"data":"UPID:pve:0006:0:1700000005:vzcreate:101:root@pam:"}`))
	}))

	_, err := c.CreateLxc(context.Background(), "pve", CreateLxcOptions{
		VMID: 101, Hostname: "ct1", OSTemplate: "local:vztmpl/debian-12.tar.zst",
		RootFS: "local-lvm:8", MemoryMB: 512, SwapMB: 512,
		Unprivileged: true,
		Net:          "net0=name=eth0,bridge=vmbr0,ip=dhcp",
	})
	if err != nil {
		t.Fatalf("CreateLxc: %v", err)
	}
	if _, err = c.CreateLxc(context.Background(), "pve", CreateLxcOptions{VMID: 102, RootFS: "local-lvm:8"}); err == nil {
		t.Fatal("missing ostemplate should be rejected")
	}
}

func TestDeleteAndMigrate(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "DELETE" && r.URL.Path == "/api2/json/nodes/pve/qemu/100":
			for k, want := range map[string]string{"purge": "1", "destroy-unreferenced-disks": "1"} {
				if got := r.URL.Query().Get(k); got != want {
					t.Errorf("query %s = %q, want %q", k, got, want)
				}
			}
			_, _ = w.Write([]byte(`{"data":"UPID:pve:0007:0:1700000006:qmdestroy:100:root@pam:"}`))
		case r.Method == "POST" && r.URL.Path == "/api2/json/nodes/pve/lxc/101/migrate":
			if r.FormValue("target") != "pve2" || r.FormValue("online") != "" {
				t.Errorf("migrate form = %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"data":"UPID:pve:0008:0:1700000007:vzmigrate:101:root@pam:"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))

	ctx := context.Background()
	if _, err := c.DeleteGuest(ctx, "pve", TypeQemu, 100, DeleteGuestOptions{Purge: true, DestroyUnreferencedDisks: true}); err != nil {
		t.Fatalf("DeleteGuest: %v", err)
	}
	if _, err := c.MigrateGuest(ctx, "pve", TypeLxc, 101, "pve2", MigrateOptions{Online: true}); err != nil {
		t.Fatalf("MigrateGuest: %v", err)
	}
	if _, err := c.MigrateGuest(ctx, "pve", TypeQemu, 100, "pve", MigrateOptions{}); err == nil {
		t.Fatal("migrate to same node should be rejected")
	}
}

func TestGuestMonitoring(t *testing.T) {
	c := newTestClient(t, jsonHandler{
		"/api2/json/cluster/resources": []map[string]any{
			{"id": "qemu/100", "vmid": 100, "name": "vm1", "node": "pve", "status": "running", "type": "qemu",
				"template": 0, "cpu": 0.3, "maxcpu": 2, "mem": 1024, "maxmem": 2048, "netin": 10.5, "tags": "a,b"},
			{"id": "lxc/101", "vmid": 101, "name": "ct1", "node": "pve", "status": "stopped", "type": "lxc", "template": "0"},
		},
		"/api2/json/nodes/pve/qemu/100/status/current": map[string]any{
			"status": "running", "cpus": 2, "name": "vm1", "qmpstatus": "running", "agent": 1, "uptime": "3600",
		},
		"/api2/json/nodes/pve/qemu/100/rrddata": []map[string]any{
			{"time": 1700000000.0, "cpu": 0.25, "mem": 1024.0, "netin": 5.0},
			{"time": 1700000060.0, "cpu": nil},
		},
	})

	guests, err := c.ListClusterGuests(context.Background())
	if err != nil || len(guests) != 2 {
		t.Fatalf("ListClusterGuests: %v %+v", err, guests)
	}
	if guests[0].Type != TypeQemu || guests[1].Type != TypeLxc || guests[1].Template.B() {
		t.Fatalf("guest decode: %+v %+v", guests[0], guests[1])
	}
	if guests[0].NetIn.Float64() != 10.5 || guests[0].Tags != "a,b" {
		t.Fatalf("guest fields: %+v", guests[0])
	}

	st, err := c.GetGuestStatus(context.Background(), "pve", TypeQemu, 100)
	if err != nil {
		t.Fatalf("GetGuestStatus: %v", err)
	}
	if st.QMPStatus != "running" || !st.Agent.B() || st.Uptime.Int64() != 3600 || st.Type != TypeQemu || st.VMID != 100 {
		t.Fatalf("status decode: %+v", st)
	}

}

func TestRrdData(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/nodes/pve/qemu/100/rrddata":
			if r.URL.Query().Get("timeframe") != "hour" {
				t.Errorf("guest timeframe = %q", r.URL.Query().Get("timeframe"))
			}
			_, _ = w.Write([]byte(`{"data":[
				{"time":1700000000,"cpu":0.1,"mem":2048,"netin":100,"netout":50},
				{"time":1700000060}
			]}`))
		case "/api2/json/nodes/pve/rrddata":
			if r.URL.Query().Get("timeframe") != "day" {
				t.Errorf("node timeframe = %q", r.URL.Query().Get("timeframe"))
			}
			_, _ = w.Write([]byte(`{"data":[{"time":1700000000,"cpu":0.05,"mem":2048,"rootfs":100.5}]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))

	points, err := c.GetGuestRrdData(context.Background(), "pve", TypeQemu, 100, TimeframeHour)
	if err != nil {
		t.Fatalf("GetGuestRrdData: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("points = %+v", points)
	}
	if points[0].Time != 1700000000 || points[0].Values["cpu"] != 0.1 || points[0].Values["netout"] != 50 {
		t.Fatalf("point0 = %+v", points[0])
	}
	if len(points[1].Values) != 0 {
		t.Fatalf("point1 should have no values: %+v", points[1])
	}
	if _, err := c.GetGuestRrdData(context.Background(), "pve", TypeQemu, 100, "decade"); err == nil {
		t.Fatal("invalid timeframe should be rejected")
	}

	nodePoints, err := c.ListNodeRrdData(context.Background(), "pve", TimeframeDay)
	if err != nil || len(nodePoints) != 1 || nodePoints[0].Values["rootfs"] != 100.5 {
		t.Fatalf("ListNodeRrdData: %v %+v", err, nodePoints)
	}
}

func TestTasksAndUPID(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// r.URL.Path 为解码后的路径（httptest 服务端已把 %3A 还原为 ':'）。
		switch {
		case r.URL.Path == "/api2/json/nodes/pve/tasks":
			_, _ = w.Write([]byte(`{"data":[
				{"upid":"UPID:pve:0010:0:1700000000:qmstart:100:root@pam!tk:","starttime":1700000000,"status":"OK","endtime":1700000030},
				{"upid":"UPID:pve:0011:0:1700000001:qmstop:100:root@pam!tk:","starttime":1700000001,"status":"command exited with code 1"},
				{"upid":"UPID:pve:0012:0:1700000002:vzdump:0:root@pam!tk:","starttime":1700000002}
			]}`))
		case strings.HasSuffix(r.URL.Path, "/tasks/UPID:pve:0013:0:1700000003:qmstart:100:root@pam!tk:/log"):
			_, _ = w.Write([]byte(`{"data":[{"n":0,"t":"TASK OK"},{"n":1,"t":"line2"}]}`))
		case strings.HasSuffix(r.URL.Path, "/tasks/UPID:pve:0013:0:1700000003:qmstart:100:root@pam!tk:"):
			_, _ = w.Write([]byte(`{"data":{"status":"running","starttime":1700000003,"upid":"UPID:pve:0013:0:1700000003:qmstart:100:root@pam!tk:"}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))

	upid := "UPID:pve:0013:0:1700000003:qmstart:100:root@pam!tk:"
	u, err := ParseUPID(upid)
	if err != nil {
		t.Fatalf("ParseUPID: %v", err)
	}
	if u.Node != "pve" || u.TaskType != "qmstart" || u.Target != "100" || u.User != "root@pam!tk" || u.StartTime != 1700000003 {
		t.Fatalf("upid parse: %+v", u)
	}
	if _, err := ParseUPID("not-a-upid"); err == nil {
		t.Fatal("non-UPID should error")
	}

	tasks, err := c.ListTasks(context.Background(), "pve", 0)
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if tasks[0].Status != TaskStatusOK || tasks[0].EndTime != 1700000030 {
		t.Fatalf("ok task: %+v", tasks[0])
	}
	if tasks[1].Status != TaskStatusError || tasks[1].ExitStatus != "command exited with code 1" {
		t.Fatalf("error task: %+v", tasks[1])
	}
	if tasks[2].Status != TaskStatusRunning || tasks[2].TaskType != "vzdump" || tasks[2].Target != "0" {
		t.Fatalf("running task: %+v", tasks[2])
	}

	st, err := c.GetTaskStatus(context.Background(), "pve", upid)
	if err != nil {
		t.Fatalf("GetTaskStatus: %v", err)
	}
	if st.Status != TaskStatusRunning {
		t.Fatalf("status = %s", st.Status)
	}

	lines, err := c.GetTaskLog(context.Background(), "pve", upid, 0, 50)
	if err != nil || len(lines) != 2 || lines[0] != "TASK OK" {
		t.Fatalf("GetTaskLog: %v %v", err, lines)
	}
}

func TestTaskPathEscaping(t *testing.T) {
	upid := "UPID:pve:1:2:3:qmx:100:root@pam!tk:"
	if got := taskPath("pve", upid); !strings.Contains(got, url.PathEscape(upid)) {
		t.Fatalf("upid must be path-escaped: %s", got)
	}
}

func TestTLSVerificationEnforced(t *testing.T) {
	srv := httptest.NewTLSServer(jsonHandler{"/api2/json/nodes": []map[string]any{{"node": "pve", "status": "online"}}})
	t.Cleanup(srv.Close)

	strict, err := NewClient(WithEndpoint(srv.URL), WithToken("root@pam!t=x")) // 不跳过校验
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := strict.ListNodes(context.Background()); err == nil {
		t.Fatal("self-signed cert must be rejected without WithInsecureSkipVerify")
	}

	insecure, err := NewClient(WithEndpoint(srv.URL), WithToken("root@pam!t=x"), WithInsecureSkipVerify())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	nodes, err := insecure.ListNodes(context.Background())
	if err != nil || len(nodes) != 1 || nodes[0].Node != "pve" {
		t.Fatalf("ListNodes: %v %+v", err, nodes)
	}
}

func TestNodeStatusDecode(t *testing.T) {
	c := newTestClient(t, jsonHandler{
		"/api2/json/nodes/pve/status": map[string]any{
			"pveversion": "pve-manager/8.2.4/faa83925c9642754", "kversion": "Linux 6.8.12-1-pve",
			"uptime": 123456, "loadavg": []string{"0.5", "0.4", "0.3"}, "cpu": 0.1, "wait": 0.01,
			"cpuinfo": map[string]any{"cores": 8, "cpus": 8, "sockets": 1, "model": "Intel"},
			"memory":  map[string]any{"total": 100, "used": 50, "free": 50},
			"swap":    map[string]any{"total": 8, "used": 0, "free": 8},
			"rootfs":  map[string]any{"total": 500, "used": 200, "free": 300},
			"ksm":     map[string]any{"shared": 1},
		},
	})
	s, err := c.GetNodeStatus(context.Background(), "pve")
	if err != nil {
		t.Fatalf("GetNodeStatus: %v", err)
	}
	if s.PVEVersion == "" || s.Memory.Used.Int64() != 50 || s.CPUInfo.Cores.Int64() != 8 ||
		s.Uptime.Int64() != 123456 || len(s.LoadAvg) != 3 || s.Ksm.Shared.Int64() != 1 {
		t.Fatalf("node status: %+v", s)
	}
	if _, err := c.GetNodeStatus(context.Background(), ""); err == nil {
		t.Fatal("empty node should be rejected")
	}
}

func TestDoEmptyBodyAndNullData(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":null}`))
	}))
	var out []Node
	// 直接驱动内部 get：data null → out 零值不报错。
	if err := c.get(context.Background(), "/anything", nil, &out); err != nil {
		t.Fatalf("null data decode: %v", err)
	}
	if out != nil {
		t.Fatalf("out should stay nil, got %+v", out)
	}
}

func TestPostFormContent(t *testing.T) {
	// 表单编码口径：application/x-www-form-urlencoded（PVE 唯一接受形态）。
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		if !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type = %q", ct)
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "snapname=nap") {
			t.Errorf("body = %q", string(body))
		}
		_, _ = w.Write([]byte(`{"data":"UPID:pve:1:0:1:x:100:u:"}`))
	}))
	if _, err := c.CreateSnapshot(context.Background(), "pve", TypeQemu, 100, "nap", "d", false); err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
}

// TestIntegrationReadOnly 是可选的真实 PVE 只读连通性测试：设置环境变量
// PVE_TEST_ENDPOINT / PVE_TEST_TOKEN（PVEAPIToken=... 整串）后运行
//
//	PVE_TEST_ENDPOINT=... PVE_TEST_TOKEN=... go test ./components/pve -run Integration -v
//
// 仅执行 GET（/version、/nodes、/cluster/resources），对 PVE 零副作用；
// 未设置环境变量时跳过。写操作绝不进入本测试。
func TestIntegrationReadOnly(t *testing.T) {
	endpoint := os.Getenv("PVE_TEST_ENDPOINT")
	token := os.Getenv("PVE_TEST_TOKEN")
	if endpoint == "" || token == "" {
		t.Skip("PVE_TEST_ENDPOINT/PVE_TEST_TOKEN not set; skip real PVE read-only check")
	}
	c, err := NewClient(WithEndpoint(endpoint), WithToken(token), WithInsecureSkipVerify())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	nodes, err := c.ListNodes(ctx)
	if err != nil {
		t.Fatalf("ListNodes (connectivity probe): %v", err)
	}
	t.Logf("nodes: %+v", nodes)

	guests, err := c.ListClusterGuests(ctx)
	if err != nil {
		t.Fatalf("ListClusterGuests: %v", err)
	}
	t.Logf("guests: %d", len(guests))
}
