package handler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/service"
)

// ListTargets 返回调用者可见的机器。
func (a *API) ListTargets(ctx context.Context, req gen.ListTargetsRequestObject) (gen.ListTargetsResponseObject, error) {
	vs, err := a.Targets.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListTargets200JSONResponse{Items: make([]gen.Target, 0, len(vs))}
	for _, v := range vs {
		dto, err := targetDTO(v)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, dto)
	}
	return resp, nil
}

// CreateTarget 接入机器。
func (a *API) CreateTarget(ctx context.Context, req gen.CreateTargetRequestObject) (gen.CreateTargetResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.CreateTargetInput{Name: b.Name, Type: string(b.Type), Labels: deref(b.Labels)}
	if b.AccessMode != nil {
		in.AccessMode = string(*b.AccessMode)
	}
	if b.MinSandboxLevel != nil {
		in.MinSandboxLevel = string(*b.MinSandboxLevel)
	}
	if sb := b.Sandbox; sb != nil {
		in.Sandbox = &domain.SandboxTarget{
			Driver: string(sb.Driver), Hosting: string(sb.Hosting), Endpoint: sb.Endpoint, Region: deref(sb.Region),
			DataProcessor: deref(sb.DataProcessor), MaxConcurrency: int32(min(max(sb.MaxConcurrency, 0), 1<<20)), //nolint:gosec // 已截断
			Acknowledged: deref(sb.AcknowledgeDataProcessing), SandboxURL: deref(sb.SandboxUrl),
		}
		if sb.EgressPolicy != nil {
			in.Sandbox.EgressPolicy = string(*sb.EgressPolicy)
		}
		if sb.PlatformEntry != nil {
			in.Sandbox.PlatformEntry = string(*sb.PlatformEntry)
		}
		if sb.PlatformEntryMigration != nil {
			in.Sandbox.PlatformEntryMigration = string(*sb.PlatformEntryMigration)
		}
		in.Sandbox.Options = sandboxOptionsIn(sb.Options)
		in.Sandbox.Settings = sandboxSettingsIn(sb.Settings)
	}
	v, err := a.Targets.Create(ctx, in)
	if err != nil {
		return nil, err
	}
	dto, err := targetDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.CreateTarget201JSONResponse(dto), nil
}

// GetTarget 返回机器详情。
func (a *API) GetTarget(ctx context.Context, req gen.GetTargetRequestObject) (gen.GetTargetResponseObject, error) {
	v, err := a.Targets.Get(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	dto, err := targetDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.GetTarget200JSONResponse(dto), nil
}

// UpdateTarget 修改机器。
func (a *API) UpdateTarget(ctx context.Context, req gen.UpdateTargetRequestObject) (gen.UpdateTargetResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.TargetUpdate{Name: req.Body.Name}
	if req.Body.MinSandboxLevel != nil {
		l := string(*req.Body.MinSandboxLevel)
		in.MinSandboxLevel = &l
	}
	if req.Body.Labels != nil {
		in.Labels = *req.Body.Labels
	}
	if req.Body.PlatformEntry != nil {
		e := string(*req.Body.PlatformEntry)
		in.PlatformEntry = &e
	}
	if req.Body.PlatformEntryMigration != nil {
		m := string(*req.Body.PlatformEntryMigration)
		in.PlatformEntryMigration = &m
	}
	if req.Body.EgressMode != nil {
		m := string(*req.Body.EgressMode)
		in.EgressMode = &m
	}
	in.AcknowledgeEgressLosses = deref(req.Body.AcknowledgeEgressLosses)
	if req.Body.Role != nil {
		r := string(*req.Body.Role)
		in.Role = &r
	}
	in.BuildEnabled = req.Body.BuildEnabled
	if req.Body.SandboxSettings != nil {
		p := sandboxSettingsIn(req.Body.SandboxSettings)
		in.SandboxSettings = &p
	}
	if sb := req.Body.Sandbox; sb != nil {
		u := &service.SandboxTargetUpdate{
			Endpoint:                  sb.Endpoint,
			SandboxURL:                sb.SandboxUrl,
			Region:                    sb.Region,
			DataProcessor:             sb.DataProcessor,
			AcknowledgeDataProcessing: deref(sb.AcknowledgeDataProcessing),
		}
		if sb.Driver != nil {
			d := string(*sb.Driver)
			u.Driver = &d
		}
		if sb.Hosting != nil {
			h := string(*sb.Hosting)
			u.Hosting = &h
		}
		if sb.EgressPolicy != nil {
			ep := string(*sb.EgressPolicy)
			u.EgressPolicy = &ep
		}
		if sb.MaxConcurrency != nil {
			mc := int32(min(max(*sb.MaxConcurrency, 0), 1<<20)) //nolint:gosec // 已截断
			u.MaxConcurrency = &mc
		}
		if sb.Options != nil {
			u.Options = sandboxOptionsIn(sb.Options)
		}
		in.Sandbox = u
	}
	v, err := a.Targets.Update(ctx, req.Target, in)
	if err != nil {
		return nil, err
	}
	dto, err := targetDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTarget200JSONResponse(dto), nil
}

// DeleteTarget 删除机器。
func (a *API) DeleteTarget(ctx context.Context, req gen.DeleteTargetRequestObject) (gen.DeleteTargetResponseObject, error) {
	if err := a.Targets.Delete(ctx, req.Target); err != nil {
		return nil, err
	}
	return gen.DeleteTarget204Response{}, nil
}

// SetTargetVisibility 设置可见范围。
func (a *API) SetTargetVisibility(ctx context.Context, req gen.SetTargetVisibilityRequestObject) (gen.SetTargetVisibilityResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Targets.SetVisibility(ctx, req.Target, string(req.Body.Mode), deref(req.Body.ProjectIds))
	if err != nil {
		return nil, err
	}
	dto, err := targetDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.SetTargetVisibility200JSONResponse(dto), nil
}

// CreateSSHInstall 经 SSH 代为安装 Node Agent（202）。
func (a *API) CreateSSHInstall(ctx context.Context, req gen.CreateSSHInstallRequestObject) (gen.CreateSSHInstallResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.SSHInstallInput{
		Host: b.Host, Username: b.Username, PrivateKey: deref(b.PrivateKey), Password: deref(b.Password),
		HostKeyFingerprint: deref(b.HostKeyFingerprint), KeepCredential: deref(b.KeepCredential),
	}
	if b.Port != nil {
		in.Port = *b.Port
	}
	rec, err := a.Targets.StartSSHInstall(ctx, req.Target, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateSSHInstall202JSONResponse(sshInstallDTO(rec)), nil
}

// GetSSHInstall 返回经 SSH 安装的进度。
func (a *API) GetSSHInstall(ctx context.Context, req gen.GetSSHInstallRequestObject) (gen.GetSSHInstallResponseObject, error) {
	rec, err := a.Targets.GetSSHInstall(ctx, req.Target, req.Install)
	if err != nil {
		return nil, err
	}
	return gen.GetSSHInstall200JSONResponse(sshInstallDTO(rec)), nil
}

func sshInstallDTO(r service.SSHInstallView) gen.SSHInstall {
	return gen.SSHInstall{
		Id: r.ID, TargetId: r.TargetID, Host: r.Host, Port: int(r.Port), Username: r.Username,
		AuthMethod: gen.SSHInstallAuthMethod(r.AuthMethod), Status: gen.SSHInstallStatus(r.Status),
		HostKeyFingerprint: r.HostKeyFingerprint, KeepCredential: r.KeepCredential, Error: r.Error, Output: r.Output,
		CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt,
	}
}

// CreateRegistrationToken 生成注册令牌与安装命令。
func (a *API) CreateRegistrationToken(ctx context.Context, req gen.CreateRegistrationTokenRequestObject) (gen.CreateRegistrationTokenResponseObject, error) {
	t, err := a.Targets.CreateRegistrationToken(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.CreateRegistrationToken201JSONResponse{Token: t.Token, ExpiresAt: t.ExpiresAt, InstallCommand: t.InstallCommand}, nil
}

// ListTargetNodes 返回节点。
func (a *API) ListTargetNodes(ctx context.Context, req gen.ListTargetNodesRequestObject) (gen.ListTargetNodesResponseObject, error) {
	nodes, err := a.Targets.ListNodes(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	resp := gen.ListTargetNodes200JSONResponse{Items: make([]gen.Node, 0, len(nodes))}
	for _, n := range nodes {
		dto, err := nodeDTO(n)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, dto)
	}
	return resp, nil
}

// DeleteTargetNode 移除节点。
func (a *API) DeleteTargetNode(ctx context.Context, req gen.DeleteTargetNodeRequestObject) (gen.DeleteTargetNodeResponseObject, error) {
	if err := a.Targets.DeleteNode(ctx, req.Target, req.Node); err != nil {
		return nil, err
	}
	return gen.DeleteTargetNode204Response{}, nil
}

// CordonNode 封锁节点。
func (a *API) CordonNode(ctx context.Context, req gen.CordonNodeRequestObject) (gen.CordonNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "cordon")
	if err != nil {
		return nil, err
	}
	return gen.CordonNode200JSONResponse(dto), nil
}

// UncordonNode 解除封锁。
func (a *API) UncordonNode(ctx context.Context, req gen.UncordonNodeRequestObject) (gen.UncordonNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "uncordon")
	if err != nil {
		return nil, err
	}
	return gen.UncordonNode200JSONResponse(dto), nil
}

// DrainNode 排空节点。
func (a *API) DrainNode(ctx context.Context, req gen.DrainNodeRequestObject) (gen.DrainNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "drain")
	if err != nil {
		return nil, err
	}
	return gen.DrainNode200JSONResponse(dto), nil
}

func (a *API) nodeOp(ctx context.Context, target, node, op string) (gen.Node, error) {
	n, err := a.Targets.SetNodeScheduling(ctx, target, node, op)
	if err != nil {
		return gen.Node{}, err
	}
	return nodeDTO(*n)
}

func targetDTO(v *service.TargetView) (gen.Target, error) {
	ready := 0
	for _, n := range v.Nodes {
		if n.Status == domain.NodeReady {
			ready++
		}
	}
	role := gen.TargetRole(v.Role)
	out := gen.Target{
		Id: v.ID, Name: v.Name, Type: gen.TargetType(v.Type), AccessMode: gen.TargetAccessMode(v.AccessMode), Visibility: gen.TargetVisibility(v.Visibility),
		ProjectIds: v.ProjectIDs, MinSandboxLevel: gen.TargetMinSandboxLevel(v.MinSandboxLevel), Labels: v.Labels,
		Status: gen.TargetStatus(v.Status), NodesTotal: len(v.Nodes), NodesReady: ready, Pool: v.Pool, CreatedAt: v.CreatedAt,
		Role: &role, BuildEnabled: &v.BuildEnabled,
	}
	if sb := v.Sandbox; sb != nil {
		cfg := &gen.SandboxTargetConfig{
			Driver: gen.SandboxTargetConfigDriver(sb.Driver), Hosting: gen.SandboxTargetConfigHosting(sb.Hosting), Endpoint: sb.Endpoint,
			Region: sb.Region, DataProcessor: sb.DataProcessor, MaxConcurrency: int(sb.MaxConcurrency),
			RunningInstances: int(sb.RunningInstances), KeyLast4: sb.KeyLast4, EgressPolicy: gen.SandboxTargetConfigEgressPolicy(sb.EgressPolicy),
			PlatformEntry: gen.SandboxPlatformEntry(sb.PlatformEntry), RelayAvailable: sb.RelayAvailable,
			InstancesOnOtherEntry: int(sb.InstancesOnOtherEntry), Options: sandboxOptionsDTO(sb.Options),
			PlatformEntryMigration: gen.SandboxPlatformEntryMigration(sb.PlatformEntryMigration),
			PlatformEntryEditable:  sb.PlatformEntryEditable, RelaySelectable: sb.RelaySelectable,
			Capabilities: sandboxCapabilitiesDTO(sb.Capabilities), Limits: sandboxLimitsDTO(sb.Limits),
			EgressMode: gen.SandboxEgressMode(sb.EgressMode), EgressModes: egressModesDTO(sb.EgressModes), EgressPending: int(sb.EgressPending),
			Settings: sandboxSettingsDTO(sb.Driver, sb.Settings), DriverOffered: sb.DriverOffered,
		}
		if sb.Check != nil {
			c := sandboxCheckDTO(*sb.Check)
			cfg.Check = &c
		}
		if sb.SandboxURL != "" {
			cfg.SandboxUrl = &sb.SandboxURL
		}
		if len(sb.Templates) > 0 {
			tpls := make([]gen.SandboxTemplate, 0, len(sb.Templates))
			for _, tp := range sb.Templates {
				tpls = append(tpls, gen.SandboxTemplate{
					Name: tp.Name, Image: tp.Image, CpuCount: int(tp.CPUCount), MemoryMb: int(tp.MemoryMB),
					Status: gen.SandboxTemplateStatus(tp.Status), Error: tp.Error, UpdatedAt: tp.UpdatedAt,
				})
			}
			cfg.Templates = &tpls
		}
		out.Sandbox = cfg
	}
	return out, nil
}

func sandboxCheckDTO(c provider.SandboxCheck) gen.SandboxCheck {
	out := gen.SandboxCheck{Ok: c.OK(), Reachable: c.Reachable, Authorized: c.Authorized, CheckedAt: c.CheckedAt}
	if c.Error != "" {
		out.Error = &c.Error
	}
	if len(c.Warnings) > 0 {
		ws := make([]gen.SandboxCheckWarnings, 0, len(c.Warnings))
		for _, w := range c.Warnings {
			ws = append(ws, gen.SandboxCheckWarnings(w))
		}
		out.Warnings = &ws
	}
	if c.Limits != nil {
		l := sandboxLimitsDTO(*c.Limits)
		out.Limits = &l
	}
	return out
}

// sandboxOptionsIn 把请求中的驱动选项转为键值（空值不保存）；按驱动的校验在 domain。
func sandboxOptionsIn(o *gen.SandboxTargetOptions) map[string]string {
	out := map[string]string{}
	if o == nil {
		return out
	}
	for k, v := range map[string]*string{"team_id": o.TeamId, "project_id": o.ProjectId, "region": o.Region, "session_cap": o.SessionCap} {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	return out
}

func sandboxOptionsDTO(opts map[string]string) gen.SandboxTargetOptions {
	get := func(k string) *string {
		if v, ok := opts[k]; ok {
			return &v
		}
		return nil
	}
	return gen.SandboxTargetOptions{TeamId: get("team_id"), ProjectId: get("project_id"), Region: get("region"), SessionCap: get("session_cap")}
}

func sandboxCapabilitiesDTO(c provider.Capabilities) gen.SandboxCapabilities {
	return gen.SandboxCapabilities{
		Persistence: gen.SandboxCapabilitiesPersistence(c.Persistence), Hibernate: gen.SandboxCapabilitiesHibernate(c.Hibernate),
		Egress: gen.SandboxCapabilitiesEgress(c.Egress), Hosting: c.Hosting, UserIsolation: c.UserIsolation, CustomImage: c.CustomImage,
		MaxRunSeconds: int64(c.MaxRun / time.Second),
	}
}

func sandboxLimitsDTO(l provider.ResourceLimits) gen.SandboxResourceLimits {
	return gen.SandboxResourceLimits{MaxCpuMillis: l.MaxCPUMillis, MaxMemoryBytes: l.MaxMemoryBytes, MaxDiskBytes: l.MaxDiskBytes}
}

func sandboxCredentialDTO(v *service.SandboxCredentialView) gen.SandboxCredential {
	return gen.SandboxCredential{KeyLast4: v.KeyLast4, Check: sandboxCheckDTO(v.Check), UpdatedAt: v.UpdatedAt}
}

// ListSandboxDrivers 返回可用的沙箱平台驱动。
func (a *API) ListSandboxDrivers(ctx context.Context, _ gen.ListSandboxDriversRequestObject) (gen.ListSandboxDriversResponseObject, error) {
	drivers, err := a.Targets.ListSandboxDrivers(ctx)
	if err != nil {
		return nil, err
	}
	selectable, err := a.Targets.RelaySelectable(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.SandboxDriverList{Items: []gen.SandboxDriver{}, RelayAvailable: a.Targets.RelayAvailable(), RelaySelectable: selectable}
	for _, d := range drivers {
		item := gen.SandboxDriver{
			Driver: gen.SandboxDriverDriver(d.Driver), Hosting: []gen.SandboxDriverHosting{},
			Capabilities: sandboxCapabilitiesDTO(d.Capabilities), Limits: sandboxLimitsDTO(d.Limits), EgressModes: egressModesDTO(d.EgressModes),
		}
		for _, h := range d.Hosting {
			item.Hosting = append(item.Hosting, gen.SandboxDriverHosting(h))
		}
		out.Items = append(out.Items, item)
	}
	return gen.ListSandboxDrivers200JSONResponse(out), nil
}

func egressModesDTO(modes []string) []gen.SandboxEgressMode {
	out := make([]gen.SandboxEgressMode, 0, len(modes))
	for _, m := range modes {
		out = append(out, gen.SandboxEgressMode(m))
	}
	return out
}

// GetTargetEgressTranslation 返回沙箱目标的原生出站策略预览（M7-6）。
func (a *API) GetTargetEgressTranslation(ctx context.Context, req gen.GetTargetEgressTranslationRequestObject) (gen.GetTargetEgressTranslationResponseObject, error) {
	v, err := a.Targets.EgressTranslation(ctx, req.Target, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	nonNil := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	out := gen.EgressTranslation{
		EgressMode: gen.SandboxEgressMode(v.EgressMode), Supported: v.Supported, PlatformAddresses: nonNil(v.Policy.Platform),
		AllowDomains: nonNil(v.Policy.AllowDomains), DenyCidrs: nonNil(v.Policy.DenyCIDRs), DenyDomains: nonNil(v.Policy.DenyDomains),
		Losses: []gen.EgressTranslationLoss{}, MaxRules: v.MaxRules,
	}
	for _, l := range v.Losses {
		out.Losses = append(out.Losses, gen.EgressTranslationLoss{Code: gen.EgressTranslationLossCode(l.Code), Dropped: l.Dropped, Rules: nonNil(l.Rules)})
	}
	if v.Error != "" {
		e := gen.EgressTranslationError(v.Error)
		out.Error = &e
	}
	return gen.GetTargetEgressTranslation200JSONResponse(out), nil
}

// SetTargetSandboxCredential 填写或更换沙箱平台的 API Key。
func (a *API) SetTargetSandboxCredential(ctx context.Context, req gen.SetTargetSandboxCredentialRequestObject) (gen.SetTargetSandboxCredentialResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Targets.SetSandboxCredential(ctx, req.Target, deref(req.Body.ApiKey))
	if err != nil {
		return nil, err
	}
	return gen.SetTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

// GetTargetSandboxCredential 返回沙箱平台凭据摘要。
func (a *API) GetTargetSandboxCredential(ctx context.Context, req gen.GetTargetSandboxCredentialRequestObject) (gen.GetTargetSandboxCredentialResponseObject, error) {
	v, err := a.Targets.GetSandboxCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

// VerifyTargetSandboxCredential 重新校验沙箱平台凭据。
func (a *API) VerifyTargetSandboxCredential(ctx context.Context, req gen.VerifyTargetSandboxCredentialRequestObject) (gen.VerifyTargetSandboxCredentialResponseObject, error) {
	v, err := a.Targets.VerifySandboxCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

func nodeDTO(n service.NodeInfo) (gen.Node, error) {
	var capacity, used gen.NodeResources
	if err := json.Unmarshal(n.Capacity, &capacity); err != nil && len(n.Capacity) > 2 {
		return gen.Node{}, err
	}
	if err := json.Unmarshal(n.Used, &used); err != nil && len(n.Used) > 2 {
		return gen.Node{}, err
	}
	out := gen.Node{
		Id: n.ID, Hostname: n.Hostname, Status: gen.NodeStatus(n.Status), AgentVersion: n.AgentVersion,
		Os: n.OS, Arch: n.Arch, Kernel: n.Kernel, FormFactor: n.FormFactor, Kvm: n.KVM, SandboxRuntimes: n.SandboxRuntimes,
		CgroupVersion: n.CgroupVersion, Capacity: capacity, Used: used, RunningInstances: int(n.RunningInstances),
		Cordoned: n.Cordoned, Draining: n.Draining, CreatedAt: n.CreatedAt, LastHeartbeatAt: n.LastHeartbeatAt,
		FirewallHealthy: n.FirewallHealthy, FirewallStatus: gen.NodeFirewallStatus(n.FirewallStatus),
	}
	if len(n.External) > 2 { // 旧版节点为 {}
		var external gen.NodeResources
		if err := json.Unmarshal(n.External, &external); err != nil {
			return gen.Node{}, err
		}
		out.External = &external
	}
	if len(n.Cluster) > 2 { // Docker 节点为 {}
		var cluster gen.ClusterInfo
		if err := json.Unmarshal(n.Cluster, &cluster); err != nil {
			return gen.Node{}, err
		}
		if cluster.NodesTruncated == nil && cluster.Nodes != nil && len(*cluster.Nodes) >= 500 {
			truncated := true
			cluster.NodesTruncated = &truncated
		}
		isTruncated := cluster.NodesTruncated != nil && *cluster.NodesTruncated
		if !isTruncated && cluster.Nodes != nil {
			if cluster.NodeCount == nil {
				total := len(*cluster.Nodes)
				cluster.NodeCount = &total
			}
			if cluster.ReadyNodeCount == nil {
				ready := 0
				for _, cn := range *cluster.Nodes {
					if cn.Ready {
						ready++
					}
				}
				cluster.ReadyNodeCount = &ready
			}
		}
		out.Cluster = &cluster
	}
	return out, nil
}

// SetTargetK8sCredential 填写或更换 K8s API 直连凭据。
func (a *API) SetTargetK8sCredential(ctx context.Context, req gen.SetTargetK8sCredentialRequestObject) (gen.SetTargetK8sCredentialResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.Targets.SetK8sCredential(ctx, req.Target, service.K8sCredentialInput{
		Kind: string(b.Kind), Kubeconfig: deref(b.Kubeconfig), APIServer: deref(b.ApiServer), CAPEM: deref(b.CaPem),
		Token: deref(b.Token), Insecure: deref(b.InsecureSkipTlsVerify),
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

// GetTargetK8sCredential 返回 K8s API 直连凭据摘要。
func (a *API) GetTargetK8sCredential(ctx context.Context, req gen.GetTargetK8sCredentialRequestObject) (gen.GetTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.GetK8sCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

// VerifyTargetK8sCredential 重新校验 K8s API 直连凭据。
func (a *API) VerifyTargetK8sCredential(ctx context.Context, req gen.VerifyTargetK8sCredentialRequestObject) (gen.VerifyTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.VerifyK8sCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

// GetTargetK8sRbac 返回 K8s API 直连的最小权限 RBAC 清单。
func (a *API) GetTargetK8sRbac(ctx context.Context, req gen.GetTargetK8sRbacRequestObject) (gen.GetTargetK8sRbacResponseObject, error) {
	m, err := a.Targets.K8sRBACManifest(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sRbac200JSONResponse{Manifest: m}, nil
}

func (a *API) k8sCredentialDTO(ctx context.Context, v *service.K8sCredentialView) gen.K8sCredential {
	c := v.Check
	check := gen.K8sCredentialCheck{
		Ok: c.OK(), Reachable: c.Reachable, Missing: nonNil(c.Missing), StorageClasses: nonNil(c.StorageClasses),
		RuntimeClasses: nonNil(c.RuntimeClasses), Warnings: a.k8sWarnings(ctx, c.Warnings), CheckedAt: c.CheckedAt.UTC(),
	}
	if c.Version != "" {
		check.Version = &c.Version
	}
	if c.Error != "" {
		check.Error = &c.Error
	}
	return gen.K8sCredential{
		Kind: gen.K8sCredentialKind(v.Kind), ApiServer: v.APIServer, TokenLast4: v.TokenLast4, InsecureSkipTlsVerify: v.Insecure,
		Check: check, UpdatedAt: v.UpdatedAt,
	}
}

// k8sWarnings 返回凭据校验的告警：message 按 Accept-Language 本地化（未登记文案的代码沿用校验时的原文），原文放在 detail。
func (a *API) k8sWarnings(ctx context.Context, ws []k8s.CheckWarning) []gen.K8sCredentialWarning {
	out := make([]gen.K8sCredentialWarning, 0, len(ws))
	for _, w := range ws {
		item := gen.K8sCredentialWarning{Code: w.Code, Message: w.Message}
		if msg, ok := a.translator().T("k8s_warning."+w.Code, nil, clientinfo.From(ctx).AcceptLanguage); ok {
			item.Message = msg
			if w.Message != "" {
				detail := w.Message
				item.Detail = &detail
			}
		}
		out = append(out, item)
	}
	return out
}
