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

from ..models.instance_egress_warning_code import InstanceEgressWarningCode
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceEgressWarning")



@_attrs_define
class InstanceEgressWarning:
    """ 最近一次出站策略警告（D-084，确认事项 117；与 `image_warning` 相同，除了经事件流 `instance.warning` 推送也保存在实例上，离线的
    客户端与不能读审计的角色也能看到原因）。只出现在 `egress=platform` 的沙箱目标上：`egress_policy_fallback`（收紧后的策略
    60 秒内没能下发，实例暂时只能访问平台地址，`reason=tighten_timeout`）、`egress_policy_unenforced`（只放行平台地址的策略也
    没能下发，实例已被停止，`reason=minimal_policy_failed`）。策略重新下发成功（含下次启动时随创建 / 恢复下发）时清除；没有时省略。

        Attributes:
            code (InstanceEgressWarningCode):
            reason (str): `tighten_timeout` / `minimal_policy_failed`（之后可能增加取值） Example: tighten_timeout.
            occurred_at (datetime.datetime):
            target_id (Union[Unset, str]):
     """

    code: InstanceEgressWarningCode
    reason: str
    occurred_at: datetime.datetime
    target_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code.value

        reason = self.reason

        occurred_at = self.occurred_at.isoformat()

        target_id = self.target_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "reason": reason,
            "occurred_at": occurred_at,
        })
        if target_id is not UNSET:
            field_dict["target_id"] = target_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = InstanceEgressWarningCode(d.pop("code"))




        reason = d.pop("reason")

        occurred_at = isoparse(d.pop("occurred_at"))




        target_id = d.pop("target_id", UNSET)

        instance_egress_warning = cls(
            code=code,
            reason=reason,
            occurred_at=occurred_at,
            target_id=target_id,
        )


        instance_egress_warning.additional_properties = d
        return instance_egress_warning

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
