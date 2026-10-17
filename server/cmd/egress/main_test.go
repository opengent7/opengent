package main

import (
	"testing"
	"time"
)

func TestBuildConfig(t *testing.T) {
	// Docker 节点：策略文件、固定代理地址、直接监听。
	cfg, err := buildConfig("/etc/opengent-egress/policy.json", "", "0.0.0.0", "172.30.0.2", "80,443", 3128, 53, "", 5*time.Second)
	if err != nil || cfg.ProxyIP.String() != "172.30.0.2" || len(cfg.ListenPorts) != 0 {
		t.Fatalf("docker config: %+v %v", cfg, err)
	}
	// K8s DaemonSet：策略 ConfigMap、Service 地址、映射到非特权端口。
	cfg, err = buildConfig("", "opengent-system/opengent-egress-policy", "0.0.0.0", "service:opengent-system/opengent-egress",
		"80=8080,443=8443", 3128, 5353, "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProxyService != "opengent-system/opengent-egress" || cfg.PolicyConfigMap == "" ||
		len(cfg.Ports) != 2 || cfg.Ports[0] != 80 || cfg.ListenPorts[80] != 8080 || cfg.ListenPorts[443] != 8443 {
		t.Fatalf("k8s config: %+v", cfg)
	}
	for name, c := range map[string]struct{ policy, cm, proxy, ports string }{
		"both policy sources":  {"/p.json", "ns/cm", "172.30.0.2", "80"},
		"no policy source":     {"", "", "172.30.0.2", "80"},
		"bad listen port":      {"/p.json", "", "172.30.0.2", "80=0"},
		"listen port conflict": {"/p.json", "", "172.30.0.2", "80=8443,443=8443"},
		"listen port is dns":   {"/p.json", "", "172.30.0.2", "80=53"},
		"bad proxy address":    {"/p.json", "", "not-an-ip", "80"},
		"ipv6 proxy address":   {"/p.json", "", "fd00::1", "80"},
	} {
		if _, err := buildConfig(c.policy, c.cm, "0.0.0.0", c.proxy, c.ports, 3128, 53, "", 5*time.Second); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
