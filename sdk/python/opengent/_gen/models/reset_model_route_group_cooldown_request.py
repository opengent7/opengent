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

from ..models.reset_model_route_group_cooldown_request_protocol import (
    ResetModelRouteGroupCooldownRequestProtocol,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ResetModelRouteGroupCooldownRequest")



@_attrs_define
class ResetModelRouteGroupCooldownRequest:
    """ 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当 `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。

        Attributes:
            member_id (Union[Unset, str]): 可选：发布快照中的稳定成员 ID，精确限定单个路由成员
            provider_id (Union[Unset, str]):
            account_id (Union[Unset, str]): 指定账户时必须同时传入 `provider_id` 或 `member_id`
            backend_model (Union[Unset, str]):
            protocol (Union[Unset, ResetModelRouteGroupCooldownRequestProtocol]): 可选：限定目标成员的上游协议，避免影响同连接同模型的其他协议成员
            reset_drain (Union[Unset, bool]): 为 true 时同时重置该发布版本的 `drain` 游标
            drain_only (Union[Unset, bool]): 为 true 时仅重置该发布版本的 `drain` 游标，不清除任何冷却、沉底或慢启动状态；不得与成员/账户筛选条件同时传入
     """

    member_id: Union[Unset, str] = UNSET
    provider_id: Union[Unset, str] = UNSET
    account_id: Union[Unset, str] = UNSET
    backend_model: Union[Unset, str] = UNSET
    protocol: Union[Unset, ResetModelRouteGroupCooldownRequestProtocol] = UNSET
    reset_drain: Union[Unset, bool] = UNSET
    drain_only: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        member_id = self.member_id

        provider_id = self.provider_id

        account_id = self.account_id

        backend_model = self.backend_model

        protocol: Union[Unset, str] = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value


        reset_drain = self.reset_drain

        drain_only = self.drain_only


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if member_id is not UNSET:
            field_dict["member_id"] = member_id
        if provider_id is not UNSET:
            field_dict["provider_id"] = provider_id
        if account_id is not UNSET:
            field_dict["account_id"] = account_id
        if backend_model is not UNSET:
            field_dict["backend_model"] = backend_model
        if protocol is not UNSET:
            field_dict["protocol"] = protocol
        if reset_drain is not UNSET:
            field_dict["reset_drain"] = reset_drain
        if drain_only is not UNSET:
            field_dict["drain_only"] = drain_only

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        member_id = d.pop("member_id", UNSET)

        provider_id = d.pop("provider_id", UNSET)

        account_id = d.pop("account_id", UNSET)

        backend_model = d.pop("backend_model", UNSET)

        _protocol = d.pop("protocol", UNSET)
        protocol: Union[Unset, ResetModelRouteGroupCooldownRequestProtocol]
        if isinstance(_protocol,  Unset):
            protocol = UNSET
        else:
            protocol = ResetModelRouteGroupCooldownRequestProtocol(_protocol)




        reset_drain = d.pop("reset_drain", UNSET)

        drain_only = d.pop("drain_only", UNSET)

        reset_model_route_group_cooldown_request = cls(
            member_id=member_id,
            provider_id=provider_id,
            account_id=account_id,
            backend_model=backend_model,
            protocol=protocol,
            reset_drain=reset_drain,
            drain_only=drain_only,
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
