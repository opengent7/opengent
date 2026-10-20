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
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..types import UNSET, Unset

T = TypeVar("T", bound="McpConnection")



@_attrs_define
class McpConnection:
    """ 
        Attributes:
            mcp_url (str):
            exchange_url (str): T3 平台模式的断言兑换端点，经 Gateway 访问，需要平台凭据
            assertion (str): 一次性 MCP 连接断言（JWT，`typ=opengent-mcp+jwt`），只在此响应中出现
            expires_at (datetime.datetime):
            access (str):
            label (str):
     """

    mcp_url: str
    exchange_url: str
    assertion: str
    expires_at: datetime.datetime
    access: str
    label: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        mcp_url = self.mcp_url

        exchange_url = self.exchange_url

        assertion = self.assertion

        expires_at = self.expires_at.isoformat()

        access = self.access

        label = self.label


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "mcp_url": mcp_url,
            "exchange_url": exchange_url,
            "assertion": assertion,
            "expires_at": expires_at,
            "access": access,
            "label": label,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        mcp_url = d.pop("mcp_url")

        exchange_url = d.pop("exchange_url")

        assertion = d.pop("assertion")

        expires_at = isoparse(d.pop("expires_at"))




        access = d.pop("access")

        label = d.pop("label")

        mcp_connection = cls(
            mcp_url=mcp_url,
            exchange_url=exchange_url,
            assertion=assertion,
            expires_at=expires_at,
            access=access,
            label=label,
        )


        mcp_connection.additional_properties = d
        return mcp_connection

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
