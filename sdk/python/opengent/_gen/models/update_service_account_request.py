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

from ..models.update_service_account_request_role import UpdateServiceAccountRequestRole
from ..models.update_service_account_request_scopes_item import (
    UpdateServiceAccountRequestScopesItem,
)
from ..models.update_service_account_request_status import (
    UpdateServiceAccountRequestStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateServiceAccountRequest")



@_attrs_define
class UpdateServiceAccountRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            description (Union[Unset, str]):
            role (Union[Unset, UpdateServiceAccountRequestRole]):
            project_ids (Union[Unset, list[str]]):
            scopes (Union[Unset, list[UpdateServiceAccountRequestScopesItem]]):
            status (Union[Unset, UpdateServiceAccountRequestStatus]):
     """

    name: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    role: Union[Unset, UpdateServiceAccountRequestRole] = UNSET
    project_ids: Union[Unset, list[str]] = UNSET
    scopes: Union[Unset, list[UpdateServiceAccountRequestScopesItem]] = UNSET
    status: Union[Unset, UpdateServiceAccountRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        description = self.description

        role: Union[Unset, str] = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value


        project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.project_ids, Unset):
            project_ids = self.project_ids



        scopes: Union[Unset, list[str]] = UNSET
        if not isinstance(self.scopes, Unset):
            scopes = []
            for scopes_item_data in self.scopes:
                scopes_item = scopes_item_data.value
                scopes.append(scopes_item)



        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if description is not UNSET:
            field_dict["description"] = description
        if role is not UNSET:
            field_dict["role"] = role
        if project_ids is not UNSET:
            field_dict["project_ids"] = project_ids
        if scopes is not UNSET:
            field_dict["scopes"] = scopes
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        description = d.pop("description", UNSET)

        _role = d.pop("role", UNSET)
        role: Union[Unset, UpdateServiceAccountRequestRole]
        if isinstance(_role,  Unset):
            role = UNSET
        else:
            role = UpdateServiceAccountRequestRole(_role)




        project_ids = cast(list[str], d.pop("project_ids", UNSET))


        scopes = []
        _scopes = d.pop("scopes", UNSET)
        for scopes_item_data in (_scopes or []):
            scopes_item = UpdateServiceAccountRequestScopesItem(scopes_item_data)



            scopes.append(scopes_item)


        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateServiceAccountRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateServiceAccountRequestStatus(_status)




        update_service_account_request = cls(
            name=name,
            description=description,
            role=role,
            project_ids=project_ids,
            scopes=scopes,
            status=status,
        )


        update_service_account_request.additional_properties = d
        return update_service_account_request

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
