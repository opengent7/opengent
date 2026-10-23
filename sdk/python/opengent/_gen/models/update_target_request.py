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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_platform_entry import SandboxPlatformEntry
from ..models.update_target_request_min_sandbox_level import (
  UpdateTargetRequestMinSandboxLevel,
)
from ..models.update_target_request_role import UpdateTargetRequestRole
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.update_target_request_labels import UpdateTargetRequestLabels





T = TypeVar("T", bound="UpdateTargetRequest")



@_attrs_define
class UpdateTargetRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            min_sandbox_level (Union[Unset, UpdateTargetRequestMinSandboxLevel]):
            labels (Union[Unset, UpdateTargetRequestLabels]):
            platform_entry (Union[Unset, SandboxPlatformEntry]): 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）的入口（D-
                080）。`direct`（默认）：平台公布的地址（`tunnel.*_public_addr`）。`relay`：部署配置的公网中继地址（`tunnel.relay_entry`），用于平台不能对公网开放、而沙箱平台（例如
                E2B 云）只允许访问公网地址时；部署未配置中继时返回 `INVALID_STATE`（`details.reason=relay_not_configured`）。只影响之后新建的沙箱，已有实例在重建前沿用原入口
            role (Union[Unset, UpdateTargetRequestRole]): 只有超级管理员可以设置（自定义镜像构建机，CI3）：`builder` 只用于平台资源池租户中的 Docker
                机器，这台机器之后只执行
                构建、不再运行实例。
            build_enabled (Union[Unset, bool]): 只有超级管理员可以设置：让这台 Docker 租户机器兼作本租户的构建机（只在部署允许
                `image_build.allow_tenant_builders` 时生效）。
     """

    name: Union[Unset, str] = UNSET
    min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel] = UNSET
    labels: Union[Unset, 'UpdateTargetRequestLabels'] = UNSET
    platform_entry: Union[Unset, SandboxPlatformEntry] = UNSET
    role: Union[Unset, UpdateTargetRequestRole] = UNSET
    build_enabled: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        name = self.name

        min_sandbox_level: Union[Unset, str] = UNSET
        if not isinstance(self.min_sandbox_level, Unset):
            min_sandbox_level = self.min_sandbox_level.value


        labels: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        platform_entry: Union[Unset, str] = UNSET
        if not isinstance(self.platform_entry, Unset):
            platform_entry = self.platform_entry.value


        role: Union[Unset, str] = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value


        build_enabled = self.build_enabled


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if min_sandbox_level is not UNSET:
            field_dict["min_sandbox_level"] = min_sandbox_level
        if labels is not UNSET:
            field_dict["labels"] = labels
        if platform_entry is not UNSET:
            field_dict["platform_entry"] = platform_entry
        if role is not UNSET:
            field_dict["role"] = role
        if build_enabled is not UNSET:
            field_dict["build_enabled"] = build_enabled

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _min_sandbox_level = d.pop("min_sandbox_level", UNSET)
        min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel]
        if isinstance(_min_sandbox_level,  Unset):
            min_sandbox_level = UNSET
        else:
            min_sandbox_level = UpdateTargetRequestMinSandboxLevel(_min_sandbox_level)




        _labels = d.pop("labels", UNSET)
        labels: Union[Unset, UpdateTargetRequestLabels]
        if isinstance(_labels,  Unset):
            labels = UNSET
        else:
            labels = UpdateTargetRequestLabels.from_dict(_labels)




        _platform_entry = d.pop("platform_entry", UNSET)
        platform_entry: Union[Unset, SandboxPlatformEntry]
        if isinstance(_platform_entry,  Unset):
            platform_entry = UNSET
        else:
            platform_entry = SandboxPlatformEntry(_platform_entry)




        _role = d.pop("role", UNSET)
        role: Union[Unset, UpdateTargetRequestRole]
        if isinstance(_role,  Unset):
            role = UNSET
        else:
            role = UpdateTargetRequestRole(_role)




        build_enabled = d.pop("build_enabled", UNSET)

        update_target_request = cls(
            name=name,
            min_sandbox_level=min_sandbox_level,
            labels=labels,
            platform_entry=platform_entry,
            role=role,
            build_enabled=build_enabled,
        )


        update_target_request.additional_properties = d
        return update_target_request

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
