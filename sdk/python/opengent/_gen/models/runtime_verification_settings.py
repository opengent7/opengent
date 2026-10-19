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

T = TypeVar("T", bound="RuntimeVerificationSettings")



@_attrs_define
class RuntimeVerificationSettings:
    """ 平台运行验证实例的位置；省略时保留已有配置。owner 必须是可在该项目创建实例的有效成员。

        Attributes:
            tenant_id (str):
            project_id (str):
            owner_id (str):
            instance_class (Union[Unset, str]):
     """

    tenant_id: str
    project_id: str
    owner_id: str
    instance_class: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        tenant_id = self.tenant_id

        project_id = self.project_id

        owner_id = self.owner_id

        instance_class = self.instance_class


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant_id": tenant_id,
            "project_id": project_id,
            "owner_id": owner_id,
        })
        if instance_class is not UNSET:
            field_dict["instance_class"] = instance_class

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tenant_id = d.pop("tenant_id")

        project_id = d.pop("project_id")

        owner_id = d.pop("owner_id")

        instance_class = d.pop("instance_class", UNSET)

        runtime_verification_settings = cls(
            tenant_id=tenant_id,
            project_id=project_id,
            owner_id=owner_id,
            instance_class=instance_class,
        )


        runtime_verification_settings.additional_properties = d
        return runtime_verification_settings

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
