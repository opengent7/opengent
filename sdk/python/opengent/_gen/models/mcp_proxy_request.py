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

from ..models.mcp_proxy_request_method import McpProxyRequestMethod
from ..models.mcp_proxy_request_status import McpProxyRequestStatus
from ..models.mcp_proxy_request_transport import McpProxyRequestTransport
from ..types import UNSET, Unset

T = TypeVar("T", bound="McpProxyRequest")



@_attrs_define
class McpProxyRequest:
    """ 远程 MCP Gateway 代理请求的单条元数据审计记录（不含任何请求/响应正文、工具参数、提示词、URL 或请求头值）。

        Attributes:
            id (str):
            project_id (str):
            user_id (str):
            instance_id (str):
            mcp_server_id (str):
            mcp_server_name (str):
            transport (McpProxyRequestTransport):
            method (McpProxyRequestMethod):
            status (McpProxyRequestStatus):
            status_code (int):
            latency_ms (int):
            bytes_in (int):
            bytes_out (int):
            occurred_at (datetime.datetime):
            error_class (Union[Unset, str]):
     """

    id: str
    project_id: str
    user_id: str
    instance_id: str
    mcp_server_id: str
    mcp_server_name: str
    transport: McpProxyRequestTransport
    method: McpProxyRequestMethod
    status: McpProxyRequestStatus
    status_code: int
    latency_ms: int
    bytes_in: int
    bytes_out: int
    occurred_at: datetime.datetime
    error_class: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        project_id = self.project_id

        user_id = self.user_id

        instance_id = self.instance_id

        mcp_server_id = self.mcp_server_id

        mcp_server_name = self.mcp_server_name

        transport = self.transport.value

        method = self.method.value

        status = self.status.value

        status_code = self.status_code

        latency_ms = self.latency_ms

        bytes_in = self.bytes_in

        bytes_out = self.bytes_out

        occurred_at = self.occurred_at.isoformat()

        error_class = self.error_class


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "project_id": project_id,
            "user_id": user_id,
            "instance_id": instance_id,
            "mcp_server_id": mcp_server_id,
            "mcp_server_name": mcp_server_name,
            "transport": transport,
            "method": method,
            "status": status,
            "status_code": status_code,
            "latency_ms": latency_ms,
            "bytes_in": bytes_in,
            "bytes_out": bytes_out,
            "occurred_at": occurred_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        project_id = d.pop("project_id")

        user_id = d.pop("user_id")

        instance_id = d.pop("instance_id")

        mcp_server_id = d.pop("mcp_server_id")

        mcp_server_name = d.pop("mcp_server_name")

        transport = McpProxyRequestTransport(d.pop("transport"))




        method = McpProxyRequestMethod(d.pop("method"))




        status = McpProxyRequestStatus(d.pop("status"))




        status_code = d.pop("status_code")

        latency_ms = d.pop("latency_ms")

        bytes_in = d.pop("bytes_in")

        bytes_out = d.pop("bytes_out")

        occurred_at = isoparse(d.pop("occurred_at"))




        error_class = d.pop("error_class", UNSET)

        mcp_proxy_request = cls(
            id=id,
            project_id=project_id,
            user_id=user_id,
            instance_id=instance_id,
            mcp_server_id=mcp_server_id,
            mcp_server_name=mcp_server_name,
            transport=transport,
            method=method,
            status=status,
            status_code=status_code,
            latency_ms=latency_ms,
            bytes_in=bytes_in,
            bytes_out=bytes_out,
            occurred_at=occurred_at,
            error_class=error_class,
        )


        mcp_proxy_request.additional_properties = d
        return mcp_proxy_request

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
