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

T = TypeVar("T", bound="GitPackageSource")



@_attrs_define
class GitPackageSource:
    """ 
        Attributes:
            url (str): HTTPS 仓库地址
            ref (Union[Unset, str]): 分支或标签；与 commit 都缺省时为默认分支
            commit (Union[Unset, str]): 固定的提交
            path (Union[Unset, str]): 仓库内的子目录
            plugin (Union[Unset, str]): 只用于 Agent 插件：从仓库的插件市场清单（`.claude-plugin/marketplace.json` 或
                `.agents/plugins/marketplace.json`）中按名称选择插件，相当于 `install <plugin>@<marketplace>`；与 `path` 二选一
            secret_id (Union[Unset, str]): 私有仓库的访问令牌（平台密钥）
     """

    url: str
    ref: Union[Unset, str] = UNSET
    commit: Union[Unset, str] = UNSET
    path: Union[Unset, str] = UNSET
    plugin: Union[Unset, str] = UNSET
    secret_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        url = self.url

        ref = self.ref

        commit = self.commit

        path = self.path

        plugin = self.plugin

        secret_id = self.secret_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "url": url,
        })
        if ref is not UNSET:
            field_dict["ref"] = ref
        if commit is not UNSET:
            field_dict["commit"] = commit
        if path is not UNSET:
            field_dict["path"] = path
        if plugin is not UNSET:
            field_dict["plugin"] = plugin
        if secret_id is not UNSET:
            field_dict["secret_id"] = secret_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        url = d.pop("url")

        ref = d.pop("ref", UNSET)

        commit = d.pop("commit", UNSET)

        path = d.pop("path", UNSET)

        plugin = d.pop("plugin", UNSET)

        secret_id = d.pop("secret_id", UNSET)

        git_package_source = cls(
            url=url,
            ref=ref,
            commit=commit,
            path=path,
            plugin=plugin,
            secret_id=secret_id,
        )


        git_package_source.additional_properties = d
        return git_package_source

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
