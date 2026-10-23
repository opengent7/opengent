import datetime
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
from dateutil.parser import isoparse

from ..models.instance_image_warning_code import InstanceImageWarningCode
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceImageWarning")



@_attrs_define
class InstanceImageWarning:
    """ 最近一次镜像警告（与事件流中的 `instance.warning` 相同，保存在实例上，离线的客户端也能看到）；没有时省略。目前只有
    `custom_image_unavailable`：实例使用的自定义镜像在推荐的 Runtime 版本上无法及时就绪（Runtime 被拉黑），平台改为在下次
    启动时使用标准镜像（`pending_image.custom_image_id` 为 null，启动后 `custom_image_id` 省略）。实例再次换到自定义镜像
    （`:upgrade` 指定 `custom_image_id` 等记录了换到自定义镜像的待生效变更，或启动时换上自定义镜像）时清除。实例可见的角色（含所有者）都能读取。

        Attributes:
            code (InstanceImageWarningCode):
            custom_image_id (str): 无法使用的自定义镜像
            reason (str): `build_failed`（重建失败或被拒绝）、`build_timeout`（24 小时未就绪）或 `build_service_unavailable`（构建服务关闭） Example:
                build_failed.
            occurred_at (datetime.datetime):
            runtime_version_id (Union[Unset, str]): 回退到的标准镜像所属的 Runtime 版本
     """

    code: InstanceImageWarningCode
    custom_image_id: str
    reason: str
    occurred_at: datetime.datetime
    runtime_version_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code.value

        custom_image_id = self.custom_image_id

        reason = self.reason

        occurred_at = self.occurred_at.isoformat()

        runtime_version_id = self.runtime_version_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "custom_image_id": custom_image_id,
            "reason": reason,
            "occurred_at": occurred_at,
        })
        if runtime_version_id is not UNSET:
            field_dict["runtime_version_id"] = runtime_version_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = InstanceImageWarningCode(d.pop("code"))




        custom_image_id = d.pop("custom_image_id")

        reason = d.pop("reason")

        occurred_at = isoparse(d.pop("occurred_at"))




        runtime_version_id = d.pop("runtime_version_id", UNSET)

        instance_image_warning = cls(
            code=code,
            custom_image_id=custom_image_id,
            reason=reason,
            occurred_at=occurred_at,
            runtime_version_id=runtime_version_id,
        )


        instance_image_warning.additional_properties = d
        return instance_image_warning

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
