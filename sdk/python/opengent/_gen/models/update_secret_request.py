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

from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateSecretRequest")



@_attrs_define
class UpdateSecretRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            env_name (Union[Unset, str]):
            file_name (Union[Unset, str]):
            value (Union[Unset, str]):
            description (Union[Unset, str]):
            allowed_project_ids (Union[Unset, list[str]]):
     """

    name: Union[Unset, str] = UNSET
    env_name: Union[Unset, str] = UNSET
    file_name: Union[Unset, str] = UNSET
    value: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        env_name = self.env_name

        file_name = self.file_name

        value = self.value

        description = self.description

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if env_name is not UNSET:
            field_dict["env_name"] = env_name
        if file_name is not UNSET:
            field_dict["file_name"] = file_name
        if value is not UNSET:
            field_dict["value"] = value
        if description is not UNSET:
            field_dict["description"] = description
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        env_name = d.pop("env_name", UNSET)

        file_name = d.pop("file_name", UNSET)

        value = d.pop("value", UNSET)

        description = d.pop("description", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        update_secret_request = cls(
            name=name,
            env_name=env_name,
            file_name=file_name,
            value=value,
            description=description,
            allowed_project_ids=allowed_project_ids,
        )


        update_secret_request.additional_properties = d
        return update_secret_request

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
