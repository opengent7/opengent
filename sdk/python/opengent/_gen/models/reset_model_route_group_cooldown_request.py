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
    """ 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当 `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。可传 `expected_revision_id` 与
    `expected_gateway_instance_id` 防止并发发布或命中其他 Gateway 副本时产生误判。

        Attributes:
            expected_revision_id (Union[Unset, str]): 可选前置条件：期望操作的当前已发布版本 ID；若发布版本已变更则返回 `409 CONFLICT`
            expected_gateway_instance_id (Union[Unset, str]): 可选前置条件：期望命中的 Gateway 副本标识（取自健康接口
                `gateway_instance_id`）；若请求落到其他副本则在变更前返回 `409 CONFLICT`
            member_id (Union[Unset, str]): 可选：发布快照中的稳定成员 ID，精确限定单个路由成员（不可为空白）
            member_index (Union[Unset, int]): 可选：发布快照中的 0-based 成员下标，用于精确定位缺少 `member_id` 的旧版快照成员，独立于 `protocol` 冷却范围筛选
            provider_id (Union[Unset, str]):
            account_id (Union[Unset, str]): 指定账户时必须同时传入 `provider_id`、`member_id` 或 `member_index`
            backend_model (Union[Unset, str]):
            protocol (Union[Unset, ResetModelRouteGroupCooldownRequestProtocol]): 可选：限定目标成员的上游协议，避免影响同连接同模型的其他协议成员
            reset_drain (Union[Unset, bool]): 为 true 时同时重置该发布版本的 `drain` 游标
            drain_only (Union[Unset, bool]): 为 true 时仅重置该发布版本的 `drain` 游标，不清除任何冷却、沉底或慢启动状态；不得与成员/账户筛选条件同时传入
     """

    expected_revision_id: Union[Unset, str] = UNSET
    expected_gateway_instance_id: Union[Unset, str] = UNSET
    member_id: Union[Unset, str] = UNSET
    member_index: Union[Unset, int] = UNSET
    provider_id: Union[Unset, str] = UNSET
    account_id: Union[Unset, str] = UNSET
    backend_model: Union[Unset, str] = UNSET
    protocol: Union[Unset, ResetModelRouteGroupCooldownRequestProtocol] = UNSET
    reset_drain: Union[Unset, bool] = UNSET
    drain_only: Union[Unset, bool] = UNSET





    def to_dict(self) -> dict[str, Any]:
        expected_revision_id = self.expected_revision_id

        expected_gateway_instance_id = self.expected_gateway_instance_id

        member_id = self.member_id

        member_index = self.member_index

        provider_id = self.provider_id

        account_id = self.account_id

        backend_model = self.backend_model

        protocol: Union[Unset, str] = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value


        reset_drain = self.reset_drain

        drain_only = self.drain_only


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if expected_revision_id is not UNSET:
            field_dict["expected_revision_id"] = expected_revision_id
        if expected_gateway_instance_id is not UNSET:
            field_dict["expected_gateway_instance_id"] = expected_gateway_instance_id
        if member_id is not UNSET:
            field_dict["member_id"] = member_id
        if member_index is not UNSET:
            field_dict["member_index"] = member_index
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
        expected_revision_id = d.pop("expected_revision_id", UNSET)

        expected_gateway_instance_id = d.pop("expected_gateway_instance_id", UNSET)

        member_id = d.pop("member_id", UNSET)

        member_index = d.pop("member_index", UNSET)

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

        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        reset_model_route_group_cooldown_request = cls(
            expected_revision_id=expected_revision_id,
            expected_gateway_instance_id=expected_gateway_instance_id,
            member_id=member_id,
            member_index=member_index,
            provider_id=provider_id,
            account_id=account_id,
            backend_model=backend_model,
            protocol=protocol,
            reset_drain=reset_drain,
            drain_only=drain_only,
        )

        return reset_model_route_group_cooldown_request

