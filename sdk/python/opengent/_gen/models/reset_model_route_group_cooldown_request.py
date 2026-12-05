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

T = TypeVar("T", bound="ResetModelRouteGroupCooldownRequest")



@_attrs_define
class ResetModelRouteGroupCooldownRequest:
    """ 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。

        Attributes:
            provider_id (Union[Unset, str]):
            account_id (Union[Unset, str]): 指定账户时必须同时传入 `provider_id`
            backend_model (Union[Unset, str]):
            reset_drain (Union[Unset, bool]): 为 true 时同时重置该发布版本的 `drain` 游标
     """

    provider_id: Union[Unset, str] = UNSET
    account_id: Union[Unset, str] = UNSET
    backend_model: Union[Unset, str] = UNSET
    reset_drain: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        account_id = self.account_id

        backend_model = self.backend_model

        reset_drain = self.reset_drain


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if provider_id is not UNSET:
            field_dict["provider_id"] = provider_id
        if account_id is not UNSET:
            field_dict["account_id"] = account_id
        if backend_model is not UNSET:
            field_dict["backend_model"] = backend_model
        if reset_drain is not UNSET:
            field_dict["reset_drain"] = reset_drain

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id", UNSET)

        account_id = d.pop("account_id", UNSET)

        backend_model = d.pop("backend_model", UNSET)

        reset_drain = d.pop("reset_drain", UNSET)

        reset_model_route_group_cooldown_request = cls(
            provider_id=provider_id,
            account_id=account_id,
            backend_model=backend_model,
            reset_drain=reset_drain,
        )


        reset_model_route_group_cooldown_request.additional_properties = d
        return reset_model_route_group_cooldown_request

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
