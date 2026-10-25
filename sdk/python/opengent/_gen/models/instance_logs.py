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

from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceLogs")



@_attrs_define
class InstanceLogs:
    """ 
        Attributes:
            lines (list[str]): 系统日志行（旧的在前；通常是 JSON 结构化日志，超长的行被截断）
            truncated (bool): 更早的行没有返回（超出 `tail`、实例内缓冲已丢弃或超出大小上限）
            collected_at (datetime.datetime):
            redactions (Union[Unset, int]): 平台设置 `redact_secrets` 开启时替换掉的 Key / 令牌个数；未开启时省略
     """

    lines: list[str]
    truncated: bool
    collected_at: datetime.datetime
    redactions: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        lines = self.lines



        truncated = self.truncated

        collected_at = self.collected_at.isoformat()

        redactions = self.redactions


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "lines": lines,
            "truncated": truncated,
            "collected_at": collected_at,
        })
        if redactions is not UNSET:
            field_dict["redactions"] = redactions

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        lines = cast(list[str], d.pop("lines"))


        truncated = d.pop("truncated")

        collected_at = isoparse(d.pop("collected_at"))




        redactions = d.pop("redactions", UNSET)

        instance_logs = cls(
            lines=lines,
            truncated=truncated,
            collected_at=collected_at,
            redactions=redactions,
        )


        instance_logs.additional_properties = d
        return instance_logs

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
