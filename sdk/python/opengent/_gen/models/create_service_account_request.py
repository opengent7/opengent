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

from ..models.create_service_account_request_role import CreateServiceAccountRequestRole
from ..models.create_service_account_request_scopes_item import (
    CreateServiceAccountRequestScopesItem,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateServiceAccountRequest")



@_attrs_define
class CreateServiceAccountRequest:
    """ 
        Attributes:
            name (str):
            role (CreateServiceAccountRequestRole):
            scopes (list[CreateServiceAccountRequestScopesItem]):
            description (Union[Unset, str]):
            project_ids (Union[Unset, list[str]]):
     """

    name: str
    role: CreateServiceAccountRequestRole
    scopes: list[CreateServiceAccountRequestScopesItem]
    description: Union[Unset, str] = UNSET
    project_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        role = self.role.value

        scopes = []
        for scopes_item_data in self.scopes:
            scopes_item = scopes_item_data.value
            scopes.append(scopes_item)



        description = self.description

        project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.project_ids, Unset):
            project_ids = self.project_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "role": role,
            "scopes": scopes,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if project_ids is not UNSET:
            field_dict["project_ids"] = project_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        role = CreateServiceAccountRequestRole(d.pop("role"))




        scopes = []
        _scopes = d.pop("scopes")
        for scopes_item_data in (_scopes):
            scopes_item = CreateServiceAccountRequestScopesItem(scopes_item_data)



            scopes.append(scopes_item)


        description = d.pop("description", UNSET)

        project_ids = cast(list[str], d.pop("project_ids", UNSET))


        create_service_account_request = cls(
            name=name,
            role=role,
            scopes=scopes,
            description=description,
            project_ids=project_ids,
        )


        create_service_account_request.additional_properties = d
        return create_service_account_request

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
