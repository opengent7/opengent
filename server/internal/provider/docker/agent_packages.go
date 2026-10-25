package docker

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// Agent 制品的挂载（PRD §9.7，plan-execution-runtime.md 6.1）：Node Agent 在节点缓存中准备好制品目录（按 SHA-256 命名），
// Provider 把它只读挂载到实例的 /opt/opengent/agents/{agent}/{version}。挂载列表计入容器规格摘要，版本变化时下次启动重建
// 容器（卷保留）；容器标签记录使用的制品，节点缓存回收时跳过仍被容器引用的目录。

// AgentPackagesTarget 是制品在实例中的挂载根目录。
const AgentPackagesTarget = "/opt/opengent/agents"

// LabelAgentPackages 记录容器挂载的制品（SHA-256，逗号分隔）。
const LabelAgentPackages = "opengent.agent_packages"

// AgentPackageMount 是一个要挂载的制品：节点缓存中名为 SHA256 的目录。
type AgentPackageMount struct {
	Agent   string `json:"agent"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

var (
	mountKeyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	mountVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	mountSHA256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (m AgentPackageMount) valid() bool {
	return mountKeyPattern.MatchString(m.Agent) && mountVersionPattern.MatchString(m.Version) && mountSHA256Pattern.MatchString(m.SHA256)
}

// agentPackageMounts 返回制品的只读挂载：Node Agent 运行在容器中时从共享卷按子路径挂载（Docker 26+），否则绑定宿主机目录。
// 字段不合法的项跳过（Node Agent 已校验，这里是防御）。
func (p *Provider) agentPackageMounts(spec Spec) []mount.Mount {
	if len(spec.AgentPackages) == 0 || (p.opts.AgentPackageDir == "" && p.opts.AgentPackageVolume == "") {
		return nil
	}
	var out []mount.Mount
	for _, m := range spec.AgentPackages {
		if !m.valid() {
			continue
		}
		target := path.Join(AgentPackagesTarget, m.Agent, m.Version)
		if v := p.opts.AgentPackageVolume; v != "" {
			out = append(out, mount.Mount{
				Type: mount.TypeVolume, Source: v, Target: target, ReadOnly: true,
				VolumeOptions: &mount.VolumeOptions{Subpath: m.SHA256, NoCopy: true},
			})
			continue
		}
		out = append(out, mount.Mount{Type: mount.TypeBind, Source: filepath.Join(p.opts.AgentPackageDir, m.SHA256), Target: target, ReadOnly: true})
	}
	return out
}

// agentPackagesLabel 返回容器标签中记录的制品。
func agentPackagesLabel(spec Spec) string {
	var shas []string
	for _, m := range spec.AgentPackages {
		if m.valid() {
			shas = append(shas, m.SHA256)
		}
	}
	return strings.Join(shas, ",")
}

// AgentPackagesInUse 返回本节点全部托管容器（含已停止的）挂载的制品，节点缓存回收时跳过它们。
func (p *Provider) AgentPackagesInUse(ctx context.Context) (map[string]bool, error) {
	res, err := p.cli.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := map[string]bool{}
	for _, c := range res.Items {
		for _, sha := range strings.Split(c.Labels[LabelAgentPackages], ",") {
			if sha != "" {
				out[sha] = true
			}
		}
	}
	return out, nil
}
