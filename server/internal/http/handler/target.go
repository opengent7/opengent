package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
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
	labels := map[string]string{}
	if err := json.Unmarshal(v.Labels, &labels); err != nil {
		return gen.Target{}, err
	}
	ready := 0
	for _, n := range v.Nodes {
		if n.Status == domain.NodeReady {
			ready++
		}
	}
	return gen.Target{
		Id: v.ID, Name: v.Name, Type: gen.TargetType(v.Type), AccessMode: gen.TargetAccessMode(v.AccessMode), Visibility: gen.TargetVisibility(v.Visibility),
		ProjectIds: v.ProjectIDs, MinSandboxLevel: gen.TargetMinSandboxLevel(v.MinSandboxLevel), Labels: labels,
		Status: gen.TargetStatus(v.Status), NodesTotal: len(v.Nodes), NodesReady: ready, CreatedAt: v.CreatedAt.Time,
	}, nil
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
		Os: n.Os, Arch: n.Arch, Kernel: n.Kernel, FormFactor: n.FormFactor, Kvm: n.Kvm, SandboxRuntimes: n.SandboxRuntimes,
		CgroupVersion: n.CgroupVersion, Capacity: capacity, Used: used, RunningInstances: int(n.RunningInstances),
		Cordoned: n.Cordoned, Draining: n.Draining, CreatedAt: n.CreatedAt.Time,
		FirewallHealthy: n.FirewallHealthy, FirewallStatus: gen.NodeFirewallStatus(n.FirewallStatus),
	}
	if n.LastHeartbeatAt.Valid {
		out.LastHeartbeatAt = &n.LastHeartbeatAt.Time
	}
	if len(n.Cluster) > 2 { // Docker 节点为 {}
		var cluster gen.ClusterInfo
		if err := json.Unmarshal(n.Cluster, &cluster); err != nil {
			return gen.Node{}, err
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
	return gen.SetTargetK8sCredential200JSONResponse(k8sCredentialDTO(v)), nil
}

// GetTargetK8sCredential 返回 K8s API 直连凭据摘要。
func (a *API) GetTargetK8sCredential(ctx context.Context, req gen.GetTargetK8sCredentialRequestObject) (gen.GetTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.GetK8sCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sCredential200JSONResponse(k8sCredentialDTO(v)), nil
}

// VerifyTargetK8sCredential 重新校验 K8s API 直连凭据。
func (a *API) VerifyTargetK8sCredential(ctx context.Context, req gen.VerifyTargetK8sCredentialRequestObject) (gen.VerifyTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.VerifyK8sCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTargetK8sCredential200JSONResponse(k8sCredentialDTO(v)), nil
}

// GetTargetK8sRbac 返回 K8s API 直连的最小权限 RBAC 清单。
func (a *API) GetTargetK8sRbac(ctx context.Context, req gen.GetTargetK8sRbacRequestObject) (gen.GetTargetK8sRbacResponseObject, error) {
	m, err := a.Targets.K8sRBACManifest(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sRbac200JSONResponse{Manifest: m}, nil
}

func k8sCredentialDTO(v *service.K8sCredentialView) gen.K8sCredential {
	c := v.Check
	check := gen.K8sCredentialCheck{
		Ok: c.OK(), Reachable: c.Reachable, Missing: nonNil(c.Missing), StorageClasses: nonNil(c.StorageClasses),
		RuntimeClasses: nonNil(c.RuntimeClasses), CheckedAt: c.CheckedAt.UTC(),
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
