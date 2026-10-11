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
