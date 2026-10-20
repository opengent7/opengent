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

from ..models.create_mcp_connection_request_access import (
    CreateMcpConnectionRequestAccess,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateMcpConnectionRequest")



@_attrs_define
class CreateMcpConnectionRequest:
    """ 
        Attributes:
            access (Union[Unset, CreateMcpConnectionRequestAccess]): MCP 客户端会话的权限（与 T3 的 MCP 授权页相同），默认 `approval-required`
            label (Union[Unset, str]): 会话显示名（在客户端的会话列表中显示），默认 `OpenGent MCP`
     """

    access: Union[Unset, CreateMcpConnectionRequestAccess] = UNSET
    label: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        access: Union[Unset, str] = UNSET
        if not isinstance(self.access, Unset):
            access = self.access.value


        label = self.label


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if access is not UNSET:
            field_dict["access"] = access
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _access = d.pop("access", UNSET)
        access: Union[Unset, CreateMcpConnectionRequestAccess]
        if isinstance(_access,  Unset):
            access = UNSET
        else:
            access = CreateMcpConnectionRequestAccess(_access)




        label = d.pop("label", UNSET)

        create_mcp_connection_request = cls(
            access=access,
            label=label,
        )


        create_mcp_connection_request.additional_properties = d
        return create_mcp_connection_request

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
