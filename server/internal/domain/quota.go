package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Quotas 是租户级配额与成员默认配额（需求文档 §6.6）。字段为 nil 表示不限制（或在覆盖中表示不覆盖）。
// 以 JSON 形式存放在 plans.default_quotas 与 tenants.quota_overrides 中，键名即 JSON 标签。
type Quotas struct {
	// 租户级上限。
	Instances        *int64 `json:"instances,omitempty"`
	RunningInstances *int64 `json:"running_instances,omitempty"`
	CPUCores         *int64 `json:"cpu_cores,omitempty"`
	MemoryGiB        *int64 `json:"memory_gib,omitempty"`
	StorageGiB       *int64 `json:"storage_gib,omitempty"`
	// 成员默认值（按租户统计），租户管理员日后可在租户设置中调整。
	MemberInstances        *int64 `json:"member_instances,omitempty"`
	MemberRunningInstances *int64 `json:"member_running_instances,omitempty"`
}

// ErrInvalidQuotas 表示配额 JSON 含未知键或负数。
var ErrInvalidQuotas = errors.New("invalid quotas")

// ParseQuotas 解析配额 JSON，拒绝未知键与负数；空输入视为空配额。
func ParseQuotas(raw []byte) (Quotas, error) {
	var q Quotas
	if len(bytes.TrimSpace(raw)) == 0 {
		return q, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return Quotas{}, fmt.Errorf("%w: %w", ErrInvalidQuotas, err)
	}
	return q, q.Validate()
}

// Validate 检查所有已设置的值非负。
func (q Quotas) Validate() error {
	for name, v := range q.fields() {
		if *v != nil && **v < 0 {
			return fmt.Errorf("%w: %s must not be negative", ErrInvalidQuotas, name)
		}
	}
	return nil
}

// JSON 返回存储用的 JSON。
func (q Quotas) JSON() []byte {
	b, _ := json.Marshal(q) // 只含整数指针，不会失败
	return b
}

// Overlay 返回以 q 为基础、用 override 中已设置的字段覆盖后的配额（套餐默认值 + 租户覆盖）。
func (q Quotas) Overlay(override Quotas) Quotas {
	out := q
	dst, src := out.fields(), override.fields()
	for name, v := range src {
		if *v != nil {
			*dst[name] = *v
		}
	}
	return out
}

func (q *Quotas) fields() map[string]**int64 {
	return map[string]**int64{
		"instances": &q.Instances, "running_instances": &q.RunningInstances,
		"cpu_cores": &q.CPUCores, "memory_gib": &q.MemoryGiB, "storage_gib": &q.StorageGiB,
		"member_instances": &q.MemberInstances, "member_running_instances": &q.MemberRunningInstances,
	}
}

// InstanceUsage 是配额检查时的当前用量（需求文档 §6.6）。
type InstanceUsage struct {
	TenantInstances, TenantRunning   int64
	ProjectInstances, ProjectRunning int64
	MemberInstances, MemberRunning   int64
	// 租户运行中实例的 CPU 与内存之和、全部实例的磁盘之和。
	TenantCPUMillis, TenantMemoryBytes, TenantDiskBytes int64
}

// QuotaExceededError 说明哪一级的哪项配额被超出。
type QuotaExceededError struct {
	Scope string // tenant / project / member
	Quota string // 配额键，与 Quotas 的 JSON 键一致
	Limit int64
}

func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("%s quota %s exceeded (limit %d)", e.Scope, e.Quota, e.Limit)
}

// CheckInstanceQuota 校验新建（creating）或启动一个实例后是否超出租户、项目、成员三级配额，任一级超限即拒绝。
// 租户级配额来自套餐与覆盖（含成员默认值），项目级来自项目覆盖。启动已有实例只检查运行相关的配额。
func CheckInstanceQuota(tenant, project Quotas, u InstanceUsage, c InstanceClass, creating bool) error {
	const gib = 1 << 30
	type check struct {
		scope, quota string
		limit        *int64
		after        int64
	}
	checks := []check{
		{"tenant", "running_instances", tenant.RunningInstances, u.TenantRunning + 1},
		{"project", "running_instances", project.RunningInstances, u.ProjectRunning + 1},
		{"member", "member_running_instances", tenant.MemberRunningInstances, u.MemberRunning + 1},
		{"tenant", "cpu_cores", scaled(tenant.CPUCores, 1000), u.TenantCPUMillis + c.CPUMillis},
		{"tenant", "memory_gib", scaled(tenant.MemoryGiB, gib), u.TenantMemoryBytes + c.MemoryBytes},
	}
	if creating {
		checks = append(checks,
			check{"tenant", "instances", tenant.Instances, u.TenantInstances + 1},
			check{"project", "instances", project.Instances, u.ProjectInstances + 1},
			check{"member", "member_instances", tenant.MemberInstances, u.MemberInstances + 1},
			check{"tenant", "storage_gib", scaled(tenant.StorageGiB, gib), u.TenantDiskBytes + c.DiskBytes},
		)
	}
	for _, ch := range checks {
		if ch.limit != nil && ch.after > *ch.limit {
			limit := *ch.limit
			switch ch.quota {
			case "cpu_cores":
				limit /= 1000
			case "memory_gib", "storage_gib":
				limit /= gib
			}
			return &QuotaExceededError{Scope: ch.scope, Quota: ch.quota, Limit: limit}
		}
	}
	return nil
}

func scaled(v *int64, factor int64) *int64 {
	if v == nil {
		return nil
	}
	s := *v * factor
	return &s
}
