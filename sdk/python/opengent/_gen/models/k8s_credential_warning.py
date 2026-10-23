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

T = TypeVar("T", bound="K8SCredentialWarning")



@_attrs_define
class K8SCredentialWarning:
    """ 
        Attributes:
            code (str): 稳定的告警代码（不翻译），客户端据此判断 Example: custom_image_pull_secret.
            message (str): 按 `Accept-Language` 本地化的说明与处理建议 Example: 集群内的隧道组件没有写入镜像拉取 Secret og-registry 的权限……请重新执行该集群的 RBAC
                清单。.
            detail (Union[Unset, str]): 校验时的原始技术细节（英文，可能省略）
     """

    code: str
    message: str
    detail: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code

        message = self.message

        detail = self.detail


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "message": message,
        })
        if detail is not UNSET:
            field_dict["detail"] = detail

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = d.pop("code")

        message = d.pop("message")

        detail = d.pop("detail", UNSET)

        k8s_credential_warning = cls(
            code=code,
            message=message,
            detail=detail,
        )


        k8s_credential_warning.additional_properties = d
        return k8s_credential_warning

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
