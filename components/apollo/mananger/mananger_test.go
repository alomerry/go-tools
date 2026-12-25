package mananger

import (
	"testing"

	"github.com/alomerry/go-tools/components/apollo"
	apollo2 "github.com/alomerry/go-tools/model/apollo"
	"github.com/stretchr/testify/assert"
)

func TestGitWebhookSecret(t *testing.T) {
	d := &apollo.Dynamic[apollo2.GitConfig]{}
	d.Store(&apollo2.GitConfig{
		Providers: map[string]apollo2.GitItemConfig{
			"gitee.com":  {WebhookSecret: "s3cr3t"},
			"github.com": {},
		},
	})
	m := &apolloCfgManager{gitDynamic: d}
	// 消费 gitCfgOnce，避免 GitCfg() 真实拉取 Apollo（未初始化的 client 会 panic）。
	m.gitCfgOnce.Do(func() {})

	assert.Equal(t, "s3cr3t", m.GitWebhookSecret("gitee.com"), "存在且已配置时回密钥")
	assert.Equal(t, "", m.GitWebhookSecret("github.com"), "存在但未配置时回空串")
	assert.Equal(t, "", m.GitWebhookSecret("example.com"), "provider 不存在时回空串")
}
