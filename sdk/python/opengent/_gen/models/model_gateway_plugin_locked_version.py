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

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPluginLockedVersion")



@_attrs_define
class ModelGatewayPluginLockedVersion:
    """ 
        Attributes:
            version (str):
            commit (Union[Unset, str]):
            image (Union[Unset, str]): 锁定的镜像（带摘要）
     """

    version: str
    commit: Union[Unset, str] = UNSET
    image: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        version = self.version

        commit = self.commit

        image = self.image


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
        })
        if commit is not UNSET:
            field_dict["commit"] = commit
        if image is not UNSET:
            field_dict["image"] = image

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        version = d.pop("version")

        commit = d.pop("commit", UNSET)

        image = d.pop("image", UNSET)

        model_gateway_plugin_locked_version = cls(
            version=version,
            commit=commit,
            image=image,
        )


        model_gateway_plugin_locked_version.additional_properties = d
        return model_gateway_plugin_locked_version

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
