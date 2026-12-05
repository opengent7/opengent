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

from ..models.mcp_remote_delivery_mode import McpRemoteDeliveryMode
from ..models.mcp_remote_transport import McpRemoteTransport
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.secret_value_ref import SecretValueRef





T = TypeVar("T", bound="McpRemote")



@_attrs_define
class McpRemote:
    """ 
        Attributes:
            url (str):
            transport (McpRemoteTransport):
            delivery_mode (Union[Unset, McpRemoteDeliveryMode]): 远程 MCP 的连接方式（D-126）：`gateway` 经平台 Gateway mTLS 代理按次鉴权、在
                Gateway 内存中注入凭据并记录元数据审计，
                真实密钥不进入实例且无需配置实例出站白名单；`direct` 由实例直接连接远程地址。
                创建直连条目时省略表示 `direct`；通过 `PATCH /mcp-servers/{mcp_server}` 更新已有条目时省略表示保留原有连接方式（显式传 `direct` 才会从 `gateway` 切回直连）。
            headers (Union[Unset, list['SecretValueRef']]):
     """

    url: str
    transport: McpRemoteTransport
    delivery_mode: Union[Unset, McpRemoteDeliveryMode] = UNSET
    headers: Union[Unset, list['SecretValueRef']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.secret_value_ref import SecretValueRef
        url = self.url

        transport = self.transport.value

        delivery_mode: Union[Unset, str] = UNSET
        if not isinstance(self.delivery_mode, Unset):
            delivery_mode = self.delivery_mode.value


        headers: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.headers, Unset):
            headers = []
            for headers_item_data in self.headers:
                headers_item = headers_item_data.to_dict()
                headers.append(headers_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "url": url,
            "transport": transport,
        })
        if delivery_mode is not UNSET:
            field_dict["delivery_mode"] = delivery_mode
        if headers is not UNSET:
            field_dict["headers"] = headers

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.secret_value_ref import SecretValueRef
        d = dict(src_dict)
        url = d.pop("url")

        transport = McpRemoteTransport(d.pop("transport"))




        _delivery_mode = d.pop("delivery_mode", UNSET)
        delivery_mode: Union[Unset, McpRemoteDeliveryMode]
        if isinstance(_delivery_mode,  Unset):
            delivery_mode = UNSET
        else:
            delivery_mode = McpRemoteDeliveryMode(_delivery_mode)




        headers: Union[Unset, list['SecretValueRef']] = UNSET
        _headers = d.pop("headers", UNSET)
        if not isinstance(_headers, Unset):
            headers = []
            for headers_item_data in _headers:
                headers_item = SecretValueRef.from_dict(headers_item_data)



                headers.append(headers_item)


        mcp_remote = cls(
            url=url,
            transport=transport,
            delivery_mode=delivery_mode,
            headers=headers,
        )


        mcp_remote.additional_properties = d
        return mcp_remote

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
