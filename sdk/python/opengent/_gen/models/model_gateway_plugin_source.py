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

T = TypeVar("T", bound="ModelGatewayPluginSource")



@_attrs_define
class ModelGatewayPluginSource:
    """ 插件代码（自有内核为 Magpie 上游与 fork 的提交）或外部后端的来源与许可证。

        Attributes:
            upstream (str):
            license_ (str):
            fork (Union[Unset, str]):
            commit (Union[Unset, str]):
     """

    upstream: str
    license_: str
    fork: Union[Unset, str] = UNSET
    commit: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        upstream = self.upstream

        license_ = self.license_

        fork = self.fork

        commit = self.commit


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "upstream": upstream,
            "license": license_,
        })
        if fork is not UNSET:
            field_dict["fork"] = fork
        if commit is not UNSET:
            field_dict["commit"] = commit

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        upstream = d.pop("upstream")

        license_ = d.pop("license")

        fork = d.pop("fork", UNSET)

        commit = d.pop("commit", UNSET)

        model_gateway_plugin_source = cls(
            upstream=upstream,
            license_=license_,
            fork=fork,
            commit=commit,
        )


        model_gateway_plugin_source.additional_properties = d
        return model_gateway_plugin_source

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
