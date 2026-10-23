package main

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
)

// TestAgentProxyFollowsEgressMode：egress=platform（M7-6）时 Agent 进程不设代理、出站入口只保留 CONNECT；对象存储仍经
// 隧道的 CONNECT 入口。其余情况与之前相同。
func TestAgentProxyFollowsEgressMode(t *testing.T) {
	for _, tc := range []struct {
		name           string
		cfg            config.RuntimeAgentEntrypoint
		proxy, objects string
		platform       bool
	}{
		{"node target", config.RuntimeAgentEntrypoint{}, "", "", false},
		{"tunnel", config.RuntimeAgentEntrypoint{InstanceTunnel: true}, "http://127.0.0.1:3128", "http://127.0.0.1:3128", false},
		{"tunnel explicit", config.RuntimeAgentEntrypoint{InstanceTunnel: true, EgressMode: "tunnel"}, "http://127.0.0.1:3128", "http://127.0.0.1:3128", false},
		{"platform", config.RuntimeAgentEntrypoint{InstanceTunnel: true, EgressMode: "platform"}, "", "http://127.0.0.1:3128", true},
		{"platform without a tunnel is ignored", config.RuntimeAgentEntrypoint{EgressMode: "platform"}, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentProxy(tc.cfg); got != tc.proxy {
				t.Errorf("agent proxy = %q, want %q", got, tc.proxy)
			}
			if got := connectEntryProxy(tc.cfg.InstanceTunnel, tc.cfg.EgressProxy); got != tc.objects {
				t.Errorf("object proxy = %q, want %q", got, tc.objects)
			}
			if got := platformEgress(tc.cfg); got != tc.platform {
				t.Errorf("platform egress = %v", got)
			}
		})
	}
}
