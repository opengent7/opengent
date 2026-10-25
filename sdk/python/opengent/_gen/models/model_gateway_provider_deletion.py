from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_provider_deletion_managed_keys import (
    ModelGatewayProviderDeletionManagedKeys,
  )





T = TypeVar("T", bound="ModelGatewayProviderDeletion")



@_attrs_define
class ModelGatewayProviderDeletion:
    """ 删除连接时尽力删除 OpenGent 在后端新建的推理 Key 的结果（`delete_managed_keys=true`，第 186 项）。只有数量与失败代码，没有 Key。

        Attributes:
            managed_keys (ModelGatewayProviderDeletionManagedKeys):
     """

    managed_keys: 'ModelGatewayProviderDeletionManagedKeys'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_provider_deletion_managed_keys import (
          ModelGatewayProviderDeletionManagedKeys,
        )
        managed_keys = self.managed_keys.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "managed_keys": managed_keys,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_provider_deletion_managed_keys import (
          ModelGatewayProviderDeletionManagedKeys,
        )
        d = dict(src_dict)
        managed_keys = ModelGatewayProviderDeletionManagedKeys.from_dict(d.pop("managed_keys"))




        model_gateway_provider_deletion = cls(
            managed_keys=managed_keys,
        )


        model_gateway_provider_deletion.additional_properties = d
        return model_gateway_provider_deletion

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
