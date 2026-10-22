import datetime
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
from dateutil.parser import isoparse

from ..models.model_gateway_upstream_model_list_error_class import (
  ModelGatewayUpstreamModelListErrorClass,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel





T = TypeVar("T", bound="ModelGatewayUpstreamModelList")



@_attrs_define
class ModelGatewayUpstreamModelList:
    """ 连接的上游模型目录（只有公开元数据，不含上游原始响应、地址与凭据）。

        Attributes:
            items (list['ModelGatewayUpstreamModel']):
            truncated (bool): 上游的模型多于 500 个，只返回了前 500 个。
            checked_at (datetime.datetime):
            error_class (Union[Unset, ModelGatewayUpstreamModelListErrorClass]): 读取失败的分类，成功时省略；取值与含义同
                `ModelGatewayConnectionTestResult.error_class`（插件没有 models 能力时为 `unsupported`）。
     """

    items: list['ModelGatewayUpstreamModel']
    truncated: bool
    checked_at: datetime.datetime
    error_class: Union[Unset, ModelGatewayUpstreamModelListErrorClass] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        truncated = self.truncated

        checked_at = self.checked_at.isoformat()

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "truncated": truncated,
            "checked_at": checked_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = ModelGatewayUpstreamModel.from_dict(items_item_data)



            items.append(items_item)


        truncated = d.pop("truncated")

        checked_at = isoparse(d.pop("checked_at"))




        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, ModelGatewayUpstreamModelListErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = ModelGatewayUpstreamModelListErrorClass(_error_class)




        model_gateway_upstream_model_list = cls(
            items=items,
            truncated=truncated,
            checked_at=checked_at,
            error_class=error_class,
        )


        model_gateway_upstream_model_list.additional_properties = d
        return model_gateway_upstream_model_list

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
