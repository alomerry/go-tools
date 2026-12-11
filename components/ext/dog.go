package ext

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	dogsdk "github.com/alomerry/dog/sdk"
	"github.com/alomerry/go-tools/components/apollo"
	"github.com/alomerry/go-tools/static/cons"
	"github.com/alomerry/go-tools/static/env"
	"github.com/sirupsen/logrus"
)

// dogApolloKey 为 dog 配置的 Apollo 键（物理键 backend.dog.cfg,dynamic，clientId
// 前缀由 apollo.GetJson 补齐）。内容示例：
//
//	{"enabled":true,"endpoint":"http://192.168.31.122:8080","env":"prod"}
//
// 依赖 ExtApollo 先行初始化（LoadExt 参数顺序），缺键/解析失败/未显式开启
// enabled 一律 Warn 后降级为不上报，绝不阻断启动。
const dogApolloKey = "dog.cfg,dynamic"

const (
	// dogBufferDir 本地缓冲目录（dog 不可达时上报数据落盘、恢复后补传）。
	dogBufferDir = "/tmp/dog-buffer"
	// dogBufferMaxBytes 本地缓冲总量上限 64MB。
	dogBufferMaxBytes = 64 << 20
	// dogBufferMaxAge 本地缓冲最长保留 24h。
	dogBufferMaxAge = 24 * time.Hour
)

func init() {
	Register(cons.ExtDog, NewDogExt)
}

type dogConfig struct {
	// Enabled 必须显式配 true 才启用（缺省/false 视为关闭，fail-closed）。
	Enabled bool `json:"enabled"`
	// Endpoint dog server 地址（OTLP/HTTP），如 http://192.168.31.122:8080。
	Endpoint string `json:"endpoint"`
	// Env 部署环境（dev/test/prod），缺省交给 SDK 默认值。
	Env string `json:"env"`
}

type dogExt struct{}

// NewDogExt 返回 dog 扩展（注册名 cons.ExtDog）。
func NewDogExt() Ext {
	return dogExt{}
}

// Init 读取 Apollo 配置并初始化 dog SDK。任何失败都只 Warn 不阻断启动：
// APM 属于旁路能力，不能成为启动硬依赖。
func (dogExt) Init(_ context.Context) error {
	cfg, err := loadDogConfig()
	if err != nil {
		logrus.WithField("err", err).Warn("dog apm disabled: load apollo config failed")
		return nil
	}
	if !cfg.Enabled {
		logrus.Warn("dog apm disabled: backend.dog.cfg enabled is not true")
		return nil
	}

	app := env.GetService()
	if app == "" {
		app = filepath.Base(os.Args[0])
	}
	if app == "" || app == "." || app == string(filepath.Separator) {
		logrus.Warn("dog apm disabled: cannot resolve app name (SERVICE empty and os.Args[0] unusable)")
		return nil
	}

	opts := []dogsdk.Option{
		dogsdk.WithAppName(app),
		dogsdk.WithBufferDir(dogBufferDir),
		dogsdk.WithBufferMaxBytes(dogBufferMaxBytes),
		dogsdk.WithBufferMaxAge(dogBufferMaxAge),
	}
	if cfg.Endpoint != "" {
		opts = append(opts, dogsdk.WithEndpoint(cfg.Endpoint))
	}
	if cfg.Env != "" {
		opts = append(opts, dogsdk.WithEnv(cfg.Env))
	}

	if err := dogsdk.Init(opts...); err != nil {
		if errors.Is(err, dogsdk.ErrAlreadyInitialized) {
			return nil
		}
		logrus.WithField("err", err).Warn("dog apm disabled: init sdk failed")
	}
	return nil
}

func loadDogConfig() (*dogConfig, error) {
	d, err := apollo.GetJson[dogConfig](dogApolloKey)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, errors.New("empty dog config")
	}
	cfg := d.Load()
	if cfg == nil {
		return nil, errors.New("empty dog config")
	}
	return cfg, nil
}
