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

const AgentPackagesTarget = "/opt/opengent/agents"

const LabelAgentPackages = "opengent.agent_packages"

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

// external: Docker volume subpath mounts require Docker Engine 26+.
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

func agentPackagesLabel(spec Spec) string {
	var shas []string
	for _, m := range spec.AgentPackages {
		if m.valid() {
			shas = append(shas, m.SHA256)
		}
	}
	return strings.Join(shas, ",")
}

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
