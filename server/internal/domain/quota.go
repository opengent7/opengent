package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
)

// Quotas 是租户级配额与成员默认配额（需求文档 §6.6）。字段为 nil 表示不限制（或在覆盖中表示不覆盖）。
// 以 JSON 形式存放在 plans.default_quotas（自定义镜像的三项在 plans.image_quotas，见 PlanColumns）与 tenants.quota_overrides
// 中，键名即 JSON 标签。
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
	// 自定义镜像（PRD §9.6，plan-custom-images.md 5.3、第 45 项；租户级）：镜像数、镜像存储（只计新增层，GiB）与每月构建分钟。
	CustomImages      *int64 `json:"custom_images,omitempty"`
	ImageStorageGiB   *int64 `json:"image_storage_gib,omitempty"`
	ImageBuildMinutes *int64 `json:"image_build_minutes,omitempty"`
}

// ErrInvalidQuotas 表示配额 JSON 无法解析或含负数。
var ErrInvalidQuotas = errors.New("invalid quotas")

// ParseQuotas 解析已保存的配额 JSON（plans.default_quotas、tenants.quota_overrides），拒绝负数；空输入视为空配额。
// 未知键被忽略：它们是较新版本增加的配额项，滚动升级窗口或回退后本版本仍要能读取（待确认第 94 项）。API 输入由生成的
// 请求类型解析，不经过这里（生成的处理函数用 ShouldBindJSON，同样不拒绝未知键）。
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

// imageQuotaKeys 是存放在 plans.image_quotas 而不是 plans.default_quotas 中的套餐配额项。早于自定义镜像的版本以严格
// 模式解析 default_quotas，遇到这些键会失败；单独存放使新旧版本可以在滚动升级窗口内共用数据库（迁移
// 20261024020000_plan_image_quotas.sql）。之后新增的配额项直接放进 default_quotas（读取时忽略未知键）。
var imageQuotaKeys = []string{"custom_images", "image_storage_gib", "image_build_minutes"}

// ParsePlanQuotas 解析套餐的两列配额：image_quotas 中已设置的项覆盖 default_quotas 中的同名项。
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

// PlanColumns 返回套餐配额两列的存储 JSON：自定义镜像的三项写入 image_quotas，其余写入 default_quotas。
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
		"custom_images": &q.CustomImages, "image_storage_gib": &q.ImageStorageGiB, "image_build_minutes": &q.ImageBuildMinutes,
	}
}

// Limits 是一级配额（租户、项目或成员，需求文档 §6.6）。字段为 nil 表示不限制（在覆盖中表示继承上级）。
// 以 JSON 形式存放在 projects.quota_overrides、memberships.quota_overrides 与 tenants.member_quota_defaults 中。
type Limits struct {
	Instances        *int64 `json:"instances,omitempty"`
	RunningInstances *int64 `json:"running_instances,omitempty"`
	CPUCores         *int64 `json:"cpu_cores,omitempty"`
	MemoryGiB        *int64 `json:"memory_gib,omitempty"`
	StorageGiB       *int64 `json:"storage_gib,omitempty"`
	// CustomImages 只用于租户与项目（plan-custom-images.md 5.3）：租户级为全部镜像数（来自套餐），项目级为该项目的项目自用
	// 镜像数。成员配额不接受该项（ValidateMember）。
	CustomImages *int64 `json:"custom_images,omitempty"`
}

// ErrMemberCustomImages 表示成员配额中设置了只用于租户与项目的 custom_images。
var ErrMemberCustomImages = fmt.Errorf("%w: custom_images is a tenant and project quota, not a member quota", ErrInvalidQuotas)

// ValidateMember 校验成员配额（成员单独配额与成员默认配额）：除 Validate 外不能设置 custom_images。
func (l Limits) ValidateMember() error {
	if err := l.Validate(); err != nil {
		return err
	}
	if l.CustomImages != nil {
		return ErrMemberCustomImages
	}
	return nil
}

// ParseLimits 解析已保存的配额 JSON（projects.quota_overrides、memberships.quota_overrides、
// tenants.member_quota_defaults），拒绝负数；空输入视为不限制。与 ParseQuotas 相同，忽略较新版本增加的未知键。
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

// Validate 检查所有已设置的值非负。
func (l Limits) Validate() error {
	for name, v := range l.fields() {
		if *v != nil && **v < 0 {
			return fmt.Errorf("%w: %s must not be negative", ErrInvalidQuotas, name)
		}
	}
	return nil
}

// JSON 返回存储用的 JSON。
func (l Limits) JSON() []byte {
	b, _ := json.Marshal(l) // 只含整数指针，不会失败
	return b
}

// Overlay 返回以 l 为基础、用 o 中已设置的字段覆盖后的配额。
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

// TenantLimits 返回租户级上限。
func (q Quotas) TenantLimits() Limits {
	return Limits{
		Instances: q.Instances, RunningInstances: q.RunningInstances, CPUCores: q.CPUCores, MemoryGiB: q.MemoryGiB, StorageGiB: q.StorageGiB,
		CustomImages: q.CustomImages,
	}
}

// CustomImageLimitExceeded 判断再创建一个镜像是否超出上限（limit 为 nil 表示不限制）。
func CustomImageLimitExceeded(count int64, limit *int64) bool {
	return limit != nil && count >= *limit
}

// MemberDefaults 返回套餐（与超级管理员覆盖）给出的成员默认配额。
func (q Quotas) MemberDefaults() Limits {
	return Limits{Instances: q.MemberInstances, RunningInstances: q.MemberRunningInstances}
}

// EffectiveMemberLimits 返回成员的生效配额：套餐给出的成员默认值 < 租户管理员设置的成员默认值 < 该成员的单独配额。
func EffectiveMemberLimits(tenant Quotas, adminDefaults, member Limits) Limits {
	return tenant.MemberDefaults().Overlay(adminDefaults).Overlay(member)
}

// ScopeUsage 是一级的当前用量：实例数、占用计算资源的实例数、运行中实例的 CPU / 内存之和，以及全部实例的磁盘与快照
// 密文大小之和（存储配额，需求文档 §5.3.7）。
type ScopeUsage struct {
	Instances   int64
	Running     int64
	CPUMillis   int64
	MemoryBytes int64
	DiskBytes   int64
}

// InstanceUsage 是配额检查时三级的当前用量（需求文档 §6.6）。
type InstanceUsage struct {
	Tenant, Project, Member ScopeUsage
}

// QuotaExceededError 说明哪一级的哪项配额被超出。
type QuotaExceededError struct {
	Scope string // tenant / project / member
	Quota string // 配额键，与 Limits 的 JSON 键一致
	Limit int64
}

// Error 描述超限的作用域、配额项与配置上限。
func (e *QuotaExceededError) Error() string {
	return fmt.Sprintf("%s quota %s exceeded (limit %d)", e.Scope, e.Quota, e.Limit)
}

// CheckInstanceQuota 校验新建（creating）或启动一个实例后是否超出租户、项目、成员三级配额，任一级超限即拒绝
// （需求文档 §6.6：三级同时生效）。启动已有实例只检查运行相关的配额（运行实例数、CPU、内存）。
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

// CheckSnapshotQuota 校验能否再创建一份快照：快照大小在打包完成前未知，因此只要求三级的存储用量（实例卷 + 已有快照）
// 都还没有达到上限；完成后的实际大小计入之后的检查（需求文档 §5.3.7"配额"）。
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

// exceedsLimit compares current+increment with limit*factor without allowing
// either arithmetic operation to wrap an int64 value.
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
