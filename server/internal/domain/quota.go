package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
)

type Quotas struct {
	Instances              *int64 `json:"instances,omitempty"`
	RunningInstances       *int64 `json:"running_instances,omitempty"`
	CPUCores               *int64 `json:"cpu_cores,omitempty"`
	MemoryGiB              *int64 `json:"memory_gib,omitempty"`
	StorageGiB             *int64 `json:"storage_gib,omitempty"`
	MemberInstances        *int64 `json:"member_instances,omitempty"`
	MemberRunningInstances *int64 `json:"member_running_instances,omitempty"`
	CustomImages           *int64 `json:"custom_images,omitempty"`
	ImageStorageGiB        *int64 `json:"image_storage_gib,omitempty"`
	ImageBuildMinutes      *int64 `json:"image_build_minutes,omitempty"`
}

var ErrInvalidQuotas = errors.New("invalid quotas")

// 忽略未知键以兼容滚动升级与回退，切勿改为严格解码。
func ParseQuotas(raw []byte) (Quotas, error) {
	var q Quotas
	if len(bytes.TrimSpace(raw)) == 0 {
		return q, nil
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return Quotas{}, fmt.Errorf("%w: %w", ErrInvalidQuotas, err)
	}
	return q, q.Validate()
}

// 单独存于 plans.image_quotas 以兼容旧版对 default_quotas 的严格解析；后续新配额项直接放 default_quotas。
var imageQuotaKeys = []string{"custom_images", "image_storage_gib", "image_build_minutes"}

func ParsePlanQuotas(defaults, images []byte) (Quotas, error) {
	base, err := ParseQuotas(defaults)
	if err != nil {
		return Quotas{}, err
	}
	img, err := ParseQuotas(images)
	if err != nil {
		return Quotas{}, err
	}
	return base.Overlay(img.onlyImageQuotas()), nil
}

func (q Quotas) PlanColumns() (defaults, images []byte) {
	base, img := q, q.onlyImageQuotas()
	f := base.fields()
	for _, k := range imageQuotaKeys {
		*f[k] = nil
	}
	return base.JSON(), img.JSON()
}

func (q Quotas) onlyImageQuotas() Quotas {
	var out Quotas
	src, dst := q.fields(), out.fields()
	for _, k := range imageQuotaKeys {
		*dst[k] = *src[k]
	}
	return out
}

func (q Quotas) Validate() error {
	for name, v := range q.fields() {
		if *v != nil && **v < 0 {
			return fmt.Errorf("%w: %s must not be negative", ErrInvalidQuotas, name)
		}
	}
	return nil
}

func (q Quotas) JSON() []byte {
	b, _ := json.Marshal(q)
	return b
}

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
		"custom_images": &q.CustomImages, "image_storage_gib": &q.ImageStorageGiB, "image_build_minutes": &q.ImageBuildMinutes,
	}
}

type Limits struct {
	Instances        *int64 `json:"instances,omitempty"`
	RunningInstances *int64 `json:"running_instances,omitempty"`
	CPUCores         *int64 `json:"cpu_cores,omitempty"`
	MemoryGiB        *int64 `json:"memory_gib,omitempty"`
	StorageGiB       *int64 `json:"storage_gib,omitempty"`
	CustomImages     *int64 `json:"custom_images,omitempty"`
}

var ErrMemberCustomImages = fmt.Errorf("%w: custom_images is a tenant and project quota, not a member quota", ErrInvalidQuotas)

func (l Limits) ValidateMember() error {
	if err := l.Validate(); err != nil {
		return err
	}
	if l.CustomImages != nil {
		return ErrMemberCustomImages
	}
	return nil
}

func ParseLimits(raw []byte) (Limits, error) {
	var l Limits
	if len(bytes.TrimSpace(raw)) == 0 {
		return l, nil
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return Limits{}, fmt.Errorf("%w: %w", ErrInvalidQuotas, err)
	}
	return l, l.Validate()
}

func (l Limits) Validate() error {
	for name, v := range l.fields() {
		if *v != nil && **v < 0 {
			return fmt.Errorf("%w: %s must not be negative", ErrInvalidQuotas, name)
		}
	}
	return nil
}

func (l Limits) JSON() []byte {
	b, _ := json.Marshal(l)
	return b
}

func (l Limits) Overlay(o Limits) Limits {
	out := l
	dst, src := out.fields(), o.fields()
	for name, v := range src {
		if *v != nil {
			*dst[name] = *v
		}
	}
	return out
}

func (l *Limits) fields() map[string]**int64 {
	return map[string]**int64{
		"instances": &l.Instances, "running_instances": &l.RunningInstances,
		"cpu_cores": &l.CPUCores, "memory_gib": &l.MemoryGiB, "storage_gib": &l.StorageGiB,
		"custom_images": &l.CustomImages,
	}
}

func (q Quotas) TenantLimits() Limits {
	return Limits{
		Instances: q.Instances, RunningInstances: q.RunningInstances, CPUCores: q.CPUCores, MemoryGiB: q.MemoryGiB, StorageGiB: q.StorageGiB,
		CustomImages: q.CustomImages,
	}
}

func CustomImageLimitExceeded(count int64, limit *int64) bool {
	return limit != nil && count >= *limit
}

func (q Quotas) MemberDefaults() Limits {
	return Limits{Instances: q.MemberInstances, RunningInstances: q.MemberRunningInstances}
}

func EffectiveMemberLimits(tenant Quotas, adminDefaults, member Limits) Limits {
	return tenant.MemberDefaults().Overlay(adminDefaults).Overlay(member)
}

type ScopeUsage struct {
	Instances   int64
	Running     int64
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

type InstanceUsage struct {
	Tenant, Project, Member ScopeUsage
}

type QuotaExceededError struct {
	Scope string
	Quota string
	Limit int64
}

func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("%s quota %s exceeded (limit %d)", e.Scope, e.Quota, e.Limit)
}

func CheckInstanceQuota(tenant, project, member Limits, u InstanceUsage, c InstanceClass, creating bool) error {
	for _, sc := range []struct {
		name   string
		limits Limits
		usage  ScopeUsage
	}{{"tenant", tenant, u.Tenant}, {"project", project, u.Project}, {"member", member, u.Member}} {
		if err := checkScope(sc.name, sc.limits, sc.usage, c, creating); err != nil {
			return err
		}
	}
	return nil
}

func checkScope(scope string, l Limits, u ScopeUsage, c InstanceClass, creating bool) error {
	const gib = 1 << 30
	type check struct {
		quota     string
		limit     *int64
		factor    int64
		current   int64
		increment int64
	}
	checks := []check{
		{"running_instances", l.RunningInstances, 1, u.Running, 1},
		{"cpu_cores", l.CPUCores, 1000, u.CPUMillis, c.CPUMillis},
		{"memory_gib", l.MemoryGiB, gib, u.MemoryBytes, c.MemoryBytes},
	}
	if creating {
		checks = append(checks,
			check{"instances", l.Instances, 1, u.Instances, 1},
			check{"storage_gib", l.StorageGiB, gib, u.DiskBytes, c.DiskBytes},
		)
	}
	for _, ch := range checks {
		if ch.limit != nil && exceedsLimit(*ch.limit, ch.current, ch.increment, ch.factor) {
			return &QuotaExceededError{Scope: scope, Quota: ch.quota, Limit: *ch.limit}
		}
	}
	return nil
}

// 快照打包前大小未知，仅校验当前三级存储未达上限，完成后再计入。
func CheckSnapshotQuota(tenant, project, member Limits, u InstanceUsage) error {
	const gib = 1 << 30
	for _, sc := range []struct {
		name   string
		limits Limits
		usage  ScopeUsage
	}{{"tenant", tenant, u.Tenant}, {"project", project, u.Project}, {"member", member, u.Member}} {
		if l := sc.limits.StorageGiB; l != nil && exceedsLimit(*l, sc.usage.DiskBytes, 1, gib) {
			return &QuotaExceededError{Scope: sc.name, Quota: "storage_gib", Limit: *l}
		}
	}
	return nil
}

// Overflow-safe check for current+increment > limit*factor (no int64 wrap).
func exceedsLimit(limit, current, increment, factor int64) bool {
	if limit < 0 || current < 0 || increment < 0 || factor < 0 {
		return true
	}
	productHi, productLo := bits.Mul64(uint64(limit), uint64(factor))
	sumLo, sumCarry := bits.Add64(uint64(current), uint64(increment), 0)
	if productHi != sumCarry {
		return sumCarry > productHi
	}
	return sumLo > productLo
}
