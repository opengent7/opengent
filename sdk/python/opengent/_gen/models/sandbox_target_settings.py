from collections.abc import Mapping
from typing import (
    TYPE_CHECKING,
    Any,
    BinaryIO,
    Generator,
    Optional,
    TextIO,
    TypeVar,
    Union,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_target_settings_resource_shape import (
    SandboxTargetSettingsResourceShape,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxTargetSettings")



@_attrs_define
class SandboxTargetSettings:
    """ 沙箱目标创建后可以修改的设置（D-083；用户待确认第 99、121 / 130 / 143、129、140 项）。与 `options`（沙箱的寻址，创建后不能修改）
    不同，这些设置可以随时经 `updateTarget` 的 `sandbox_settings` 修改，省略的项保持不变（创建时省略的项为默认值，即确认时的行为）。
    所有项在请求中都可以省略（没有 schema 默认值，便于部分修改）；响应中总是给出全部适用的项：`snapshot_retention`、`snapshot_expiration_days`、`resource_shape`
    只用于 `vercel`，其他驱动设置它们为
    `INVALID_ARGUMENT`。

        Example:
            {'strict_account_checks': False, 'custom_images': True, 'snapshot_retention': 1, 'snapshot_expiration_days': 0,
                'resource_shape': 'round_up'}

        Attributes:
            strict_account_checks (Union[Unset, bool]): 严格账号校验。默认
                false：驱动无法确认的账号条件只作为提示（`daytona_network_tier_unknown`、`daytona_registry_permission`、
                `vercel_plan_unknown`），目标仍为 ready。为 true 时这些提示按校验失败处理，目标为 `not_ready`，`check.error` 以该提示代码开头；
                修改后立即按最近一次校验结果重新判断（不重新访问平台）。对没有这类提示的驱动（`opensandbox`、`e2b`）没有影响
            custom_images (Union[Unset, bool]): 是否在这个目标上运行自定义镜像（驱动支持时默认 true）。为 false
                时使用自定义镜像的实例不调度到该目标、也不能指定该目标创建（`capabilities.custom_image` 为 false），例如私有仓库拉取尚未在该平台上验证时；已在该目标上的实例不受影响
            snapshot_retention (Union[Unset, int]): `vercel`：每个持久沙箱保留的最近快照份数（Vercel `keepLastSnapshots.count`，1–10，默认
                1），淘汰的快照立即删除。修改后在实例下一次启动或唤醒时改为新值
            snapshot_expiration_days (Union[Unset, int]): `vercel`：快照自最后一次使用起的过期天数，`0`（默认）为永不过期。设置后长期休眠的实例的快照会过期，唤醒失败，数据只能从
                OpenGent 快照重建（建议同时开启定时快照）。修改后在实例下一次启动或唤醒时改为新值
            resource_shape (Union[Unset, SandboxTargetSettingsResourceShape]): `vercel`：规格不符合 Vercel 固定配比（vCPU 为 1 或偶数、每
                vCPU 2 GB 内存）时的处理。`round_up`（默认）：取能同时满足 CPU 与内存的最小配比，可能大于规格（按 vCPU 计费，配额仍按规格计算）。`reject`：这样的规格不调度到该目标（实例失败原因
                `NO_CAPACITY`，消息写明会取整成的资源）；已在该目标上的实例照常启动
     """

    strict_account_checks: Union[Unset, bool] = UNSET
    custom_images: Union[Unset, bool] = UNSET
    snapshot_retention: Union[Unset, int] = UNSET
    snapshot_expiration_days: Union[Unset, int] = UNSET
    resource_shape: Union[Unset, SandboxTargetSettingsResourceShape] = UNSET





    def to_dict(self) -> dict[str, Any]:
        strict_account_checks = self.strict_account_checks

        custom_images = self.custom_images

        snapshot_retention = self.snapshot_retention

        snapshot_expiration_days = self.snapshot_expiration_days

        resource_shape: Union[Unset, str] = UNSET
        if not isinstance(self.resource_shape, Unset):
            resource_shape = self.resource_shape.value



        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if strict_account_checks is not UNSET:
            field_dict["strict_account_checks"] = strict_account_checks
        if custom_images is not UNSET:
            field_dict["custom_images"] = custom_images
        if snapshot_retention is not UNSET:
            field_dict["snapshot_retention"] = snapshot_retention
        if snapshot_expiration_days is not UNSET:
            field_dict["snapshot_expiration_days"] = snapshot_expiration_days
        if resource_shape is not UNSET:
            field_dict["resource_shape"] = resource_shape

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        strict_account_checks = d.pop("strict_account_checks", UNSET)

        custom_images = d.pop("custom_images", UNSET)

        snapshot_retention = d.pop("snapshot_retention", UNSET)

        snapshot_expiration_days = d.pop("snapshot_expiration_days", UNSET)

        _resource_shape = d.pop("resource_shape", UNSET)
        resource_shape: Union[Unset, SandboxTargetSettingsResourceShape]
        if isinstance(_resource_shape,  Unset):
            resource_shape = UNSET
        else:
            resource_shape = SandboxTargetSettingsResourceShape(_resource_shape)




        sandbox_target_settings = cls(
            strict_account_checks=strict_account_checks,
            custom_images=custom_images,
            snapshot_retention=snapshot_retention,
            snapshot_expiration_days=snapshot_expiration_days,
            resource_shape=resource_shape,
        )

        return sandbox_target_settings

