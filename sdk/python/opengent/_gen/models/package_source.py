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

from ..models.package_source_type import PackageSourceType
from ..types import UNSET, Unset

T = TypeVar("T", bound="PackageSource")



@_attrs_define
class PackageSource:
    """ 
        Attributes:
            type_ (PackageSourceType):
            url (Union[Unset, str]):
            ref (Union[Unset, str]):
            commit (Union[Unset, str]):
            path (Union[Unset, str]):
            plugin (Union[Unset, str]):
     """

    type_: PackageSourceType
    url: Union[Unset, str] = UNSET
    ref: Union[Unset, str] = UNSET
    commit: Union[Unset, str] = UNSET
    path: Union[Unset, str] = UNSET
    plugin: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        url = self.url

        ref = self.ref

        commit = self.commit

        path = self.path

        plugin = self.plugin


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "type": type_,
        })
        if url is not UNSET:
            field_dict["url"] = url
        if ref is not UNSET:
            field_dict["ref"] = ref
        if commit is not UNSET:
            field_dict["commit"] = commit
        if path is not UNSET:
            field_dict["path"] = path
        if plugin is not UNSET:
            field_dict["plugin"] = plugin

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        type_ = PackageSourceType(d.pop("type"))




        url = d.pop("url", UNSET)

        ref = d.pop("ref", UNSET)

        commit = d.pop("commit", UNSET)

        path = d.pop("path", UNSET)

        plugin = d.pop("plugin", UNSET)

        package_source = cls(
            type_=type_,
            url=url,
            ref=ref,
            commit=commit,
            path=path,
            plugin=plugin,
        )


        package_source.additional_properties = d
        return package_source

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
