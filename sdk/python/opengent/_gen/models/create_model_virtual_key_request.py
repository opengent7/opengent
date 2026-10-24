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

T = TypeVar("T", bound="CreateModelVirtualKeyRequest")



@_attrs_define
class CreateModelVirtualKeyRequest:
    """ 
        Attributes:
            project_id (str):
            name (Union[Unset, str]):
            ttl_days (Union[Unset, int]): 有效期（天）；省略时为 30 天与策略上限中的较小者
            instance_id (Union[Unset, str]):
            route_group_ids (Union[Unset, list[str]]):
            model_patterns (Union[Unset, list[str]]):
     """

    project_id: str
    name: Union[Unset, str] = UNSET
    ttl_days: Union[Unset, int] = UNSET
    instance_id: Union[Unset, str] = UNSET
    route_group_ids: Union[Unset, list[str]] = UNSET
    model_patterns: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        project_id = self.project_id

        name = self.name

        ttl_days = self.ttl_days

        instance_id = self.instance_id

        route_group_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.route_group_ids, Unset):
            route_group_ids = self.route_group_ids



        model_patterns: Union[Unset, list[str]] = UNSET
        if not isinstance(self.model_patterns, Unset):
            model_patterns = self.model_patterns




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "project_id": project_id,
        })
        if name is not UNSET:
            field_dict["name"] = name
        if ttl_days is not UNSET:
            field_dict["ttl_days"] = ttl_days
        if instance_id is not UNSET:
            field_dict["instance_id"] = instance_id
        if route_group_ids is not UNSET:
            field_dict["route_group_ids"] = route_group_ids
        if model_patterns is not UNSET:
            field_dict["model_patterns"] = model_patterns

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        project_id = d.pop("project_id")

        name = d.pop("name", UNSET)

        ttl_days = d.pop("ttl_days", UNSET)

        instance_id = d.pop("instance_id", UNSET)

        route_group_ids = cast(list[str], d.pop("route_group_ids", UNSET))


        model_patterns = cast(list[str], d.pop("model_patterns", UNSET))


        create_model_virtual_key_request = cls(
            project_id=project_id,
            name=name,
            ttl_days=ttl_days,
            instance_id=instance_id,
            route_group_ids=route_group_ids,
            model_patterns=model_patterns,
        )


        create_model_virtual_key_request.additional_properties = d
        return create_model_virtual_key_request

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
