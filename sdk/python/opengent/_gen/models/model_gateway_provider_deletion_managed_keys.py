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

T = TypeVar("T", bound="ModelGatewayProviderDeletionManagedKeys")



@_attrs_define
class ModelGatewayProviderDeletionManagedKeys:
    """ 
        Attributes:
            deleted (int): 在后端删除（或已不存在）的 Key 数
            failed (int): 没有删除、仍留在后端的 Key 数
            error_code (Union[Unset, str]):
                没有全部删除时的失败代码：`version_mismatch`（后端版本不是锁定版本，不写入）或管理读取的失败分类（`management_forbidden`、`timeout`、`upstream_http`…）
     """

    deleted: int
    failed: int
    error_code: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        deleted = self.deleted

        failed = self.failed

        error_code = self.error_code


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "deleted": deleted,
            "failed": failed,
        })
        if error_code is not UNSET:
            field_dict["error_code"] = error_code

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deleted = d.pop("deleted")

        failed = d.pop("failed")

        error_code = d.pop("error_code", UNSET)

        model_gateway_provider_deletion_managed_keys = cls(
            deleted=deleted,
            failed=failed,
            error_code=error_code,
        )


        model_gateway_provider_deletion_managed_keys.additional_properties = d
        return model_gateway_provider_deletion_managed_keys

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
