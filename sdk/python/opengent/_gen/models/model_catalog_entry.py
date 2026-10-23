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

from ..models.model_catalog_entry_disabled_reason import ModelCatalogEntryDisabledReason
from ..models.model_catalog_entry_protocols_item import ModelCatalogEntryProtocolsItem
from ..models.model_catalog_entry_source import ModelCatalogEntrySource
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_price import ModelPrice





T = TypeVar("T", bound="ModelCatalogEntry")



@_attrs_define
class ModelCatalogEntry:
    """ 
        Attributes:
            id (str):
            provider_id (str):
            backend_model (str): 后端（上游或外部平台）的模型名
            backend_route_ref (str): 外部平台的分组 / 通道引用；自有类型为空
            model_slug (str): 对外模型名
            display_name (str):
            protocols (list[ModelCatalogEntryProtocolsItem]):
            source (ModelCatalogEntrySource):
            enabled (bool):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            context_tokens (Union[Unset, int]): 上下文长度；省略表示未知
            price (Union[Unset, ModelPrice]): 模型目录条目的价格（每百万 Token，十进制字符串，最多 10 位小数）。用于估算 LLM 用量的内部成本，不是供应商账单。四类 Token
                互不包含；缓存读写价格可省略，省略时有对应缓存 Token 的请求不计价（`unpriced`），不按输入价格猜测。
            disabled_reason (Union[Unset, ModelCatalogEntryDisabledReason]): 停用原因：`upstream_missing`
                表示模型同步发现上游已没有该模型而自动停用（管理员启用时清除）；手工停用或启用时省略
            disabled_at (Union[Unset, datetime.datetime]): 自动停用的时间；没有 `disabled_reason` 时省略
     """

    id: str
    provider_id: str
    backend_model: str
    backend_route_ref: str
    model_slug: str
    display_name: str
    protocols: list[ModelCatalogEntryProtocolsItem]
    source: ModelCatalogEntrySource
    enabled: bool
    created_at: datetime.datetime
    updated_at: datetime.datetime
    context_tokens: Union[Unset, int] = UNSET
    price: Union[Unset, 'ModelPrice'] = UNSET
    disabled_reason: Union[Unset, ModelCatalogEntryDisabledReason] = UNSET
    disabled_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_price import ModelPrice
        id = self.id

        provider_id = self.provider_id

        backend_model = self.backend_model

        backend_route_ref = self.backend_route_ref

        model_slug = self.model_slug

        display_name = self.display_name

        protocols = []
        for protocols_item_data in self.protocols:
            protocols_item = protocols_item_data.value
            protocols.append(protocols_item)



        source = self.source.value

        enabled = self.enabled

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        context_tokens = self.context_tokens

        price: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.price, Unset):
            price = self.price.to_dict()

        disabled_reason: Union[Unset, str] = UNSET
        if not isinstance(self.disabled_reason, Unset):
            disabled_reason = self.disabled_reason.value


        disabled_at: Union[Unset, str] = UNSET
        if not isinstance(self.disabled_at, Unset):
            disabled_at = self.disabled_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "provider_id": provider_id,
            "backend_model": backend_model,
            "backend_route_ref": backend_route_ref,
            "model_slug": model_slug,
            "display_name": display_name,
            "protocols": protocols,
            "source": source,
            "enabled": enabled,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if context_tokens is not UNSET:
            field_dict["context_tokens"] = context_tokens
        if price is not UNSET:
            field_dict["price"] = price
        if disabled_reason is not UNSET:
            field_dict["disabled_reason"] = disabled_reason
        if disabled_at is not UNSET:
            field_dict["disabled_at"] = disabled_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_price import ModelPrice
        d = dict(src_dict)
        id = d.pop("id")

        provider_id = d.pop("provider_id")

        backend_model = d.pop("backend_model")

        backend_route_ref = d.pop("backend_route_ref")

        model_slug = d.pop("model_slug")

        display_name = d.pop("display_name")

        protocols = []
        _protocols = d.pop("protocols")
        for protocols_item_data in (_protocols):
            protocols_item = ModelCatalogEntryProtocolsItem(protocols_item_data)



            protocols.append(protocols_item)


        source = ModelCatalogEntrySource(d.pop("source"))




        enabled = d.pop("enabled")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        context_tokens = d.pop("context_tokens", UNSET)

        _price = d.pop("price", UNSET)
        price: Union[Unset, ModelPrice]
        if isinstance(_price,  Unset):
            price = UNSET
        else:
            price = ModelPrice.from_dict(_price)




        _disabled_reason = d.pop("disabled_reason", UNSET)
        disabled_reason: Union[Unset, ModelCatalogEntryDisabledReason]
        if isinstance(_disabled_reason,  Unset):
            disabled_reason = UNSET
        else:
            disabled_reason = ModelCatalogEntryDisabledReason(_disabled_reason)




        _disabled_at = d.pop("disabled_at", UNSET)
        disabled_at: Union[Unset, datetime.datetime]
        if isinstance(_disabled_at,  Unset):
            disabled_at = UNSET
        else:
            disabled_at = isoparse(_disabled_at)




        model_catalog_entry = cls(
            id=id,
            provider_id=provider_id,
            backend_model=backend_model,
            backend_route_ref=backend_route_ref,
            model_slug=model_slug,
            display_name=display_name,
            protocols=protocols,
            source=source,
            enabled=enabled,
            created_at=created_at,
            updated_at=updated_at,
            context_tokens=context_tokens,
            price=price,
            disabled_reason=disabled_reason,
            disabled_at=disabled_at,
        )


        model_catalog_entry.additional_properties = d
        return model_catalog_entry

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
