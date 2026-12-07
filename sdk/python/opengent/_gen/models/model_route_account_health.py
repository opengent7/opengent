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

from ..models.model_route_account_health_account_status import (
  ModelRouteAccountHealthAccountStatus,
)
from ..models.model_route_account_health_status import ModelRouteAccountHealthStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_cooldown import ModelRouteCooldown





T = TypeVar("T", bound="ModelRouteAccountHealth")



@_attrs_define
class ModelRouteAccountHealth:
    """ 路由成员下单个账户（或外部连接级推理凭据）的实时运行态与静态状态（D-125）。

        Attributes:
            account_id (str): 账户 ID；外部连接级推理凭据为空字符串
            account_label (str):
            account_status (ModelRouteAccountHealthAccountStatus):
            status (ModelRouteAccountHealthStatus):
            inflight (int):
            queued (int):
            max_concurrency (int): 生效中的并发上限（账户覆盖优先于网关默认值；0 表示不限）
            max_rpm (int): 生效中的每分钟请求数上限（账户覆盖优先于网关默认值；0 表示不限）
            decayed_tokens (int): `least_used` 使用的 1 小时半衰期衰减 Token 计数
            sunk (bool): 是否处于限流沉底状态
            slow_starts (int): 连续首内容慢启动次数（达到 2 次触发模型级冷却并清零）
            recent_rpm (Union[Unset, int]): 近 60 秒内已发往上游的请求数（仅在 `max_rpm > 0` 启用限速计量时返回，不含已预约尚未发出的未来占位；不限速时省略）
            drain_active (Union[Unset, bool]): `drain` 策略下该账户是否为当前消耗位
            ttft_ms (Union[Unset, int]): 近期首内容耗时 EMA（毫秒，超过半衰期无样本时省略）
            tps (Union[Unset, float]): 近期输出速率 EMA（tokens/s，无样本时省略）
            cooldown (Union[Unset, ModelRouteCooldown]): 账户或候选当前生效的内存冷却信息（仅固定枚举与时间计数，不含上游错误正文，D-076 / D-125）。
     """

    account_id: str
    account_label: str
    account_status: ModelRouteAccountHealthAccountStatus
    status: ModelRouteAccountHealthStatus
    inflight: int
    queued: int
    max_concurrency: int
    max_rpm: int
    decayed_tokens: int
    sunk: bool
    slow_starts: int
    recent_rpm: Union[Unset, int] = UNSET
    drain_active: Union[Unset, bool] = UNSET
    ttft_ms: Union[Unset, int] = UNSET
    tps: Union[Unset, float] = UNSET
    cooldown: Union[Unset, 'ModelRouteCooldown'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_cooldown import ModelRouteCooldown
        account_id = self.account_id

        account_label = self.account_label

        account_status = self.account_status.value

        status = self.status.value

        inflight = self.inflight

        queued = self.queued

        max_concurrency = self.max_concurrency

        max_rpm = self.max_rpm

        decayed_tokens = self.decayed_tokens

        sunk = self.sunk

        slow_starts = self.slow_starts

        recent_rpm = self.recent_rpm

        drain_active = self.drain_active

        ttft_ms = self.ttft_ms

        tps = self.tps

        cooldown: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.cooldown, Unset):
            cooldown = self.cooldown.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "account_id": account_id,
            "account_label": account_label,
            "account_status": account_status,
            "status": status,
            "inflight": inflight,
            "queued": queued,
            "max_concurrency": max_concurrency,
            "max_rpm": max_rpm,
            "decayed_tokens": decayed_tokens,
            "sunk": sunk,
            "slow_starts": slow_starts,
        })
        if recent_rpm is not UNSET:
            field_dict["recent_rpm"] = recent_rpm
        if drain_active is not UNSET:
            field_dict["drain_active"] = drain_active
        if ttft_ms is not UNSET:
            field_dict["ttft_ms"] = ttft_ms
        if tps is not UNSET:
            field_dict["tps"] = tps
        if cooldown is not UNSET:
            field_dict["cooldown"] = cooldown

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_cooldown import ModelRouteCooldown
        d = dict(src_dict)
        account_id = d.pop("account_id")

        account_label = d.pop("account_label")

        account_status = ModelRouteAccountHealthAccountStatus(d.pop("account_status"))




        status = ModelRouteAccountHealthStatus(d.pop("status"))




        inflight = d.pop("inflight")

        queued = d.pop("queued")

        max_concurrency = d.pop("max_concurrency")

        max_rpm = d.pop("max_rpm")

        decayed_tokens = d.pop("decayed_tokens")

        sunk = d.pop("sunk")

        slow_starts = d.pop("slow_starts")

        recent_rpm = d.pop("recent_rpm", UNSET)

        drain_active = d.pop("drain_active", UNSET)

        ttft_ms = d.pop("ttft_ms", UNSET)

        tps = d.pop("tps", UNSET)

        _cooldown = d.pop("cooldown", UNSET)
        cooldown: Union[Unset, ModelRouteCooldown]
        if isinstance(_cooldown,  Unset):
            cooldown = UNSET
        else:
            cooldown = ModelRouteCooldown.from_dict(_cooldown)




        model_route_account_health = cls(
            account_id=account_id,
            account_label=account_label,
            account_status=account_status,
            status=status,
            inflight=inflight,
            queued=queued,
            max_concurrency=max_concurrency,
            max_rpm=max_rpm,
            decayed_tokens=decayed_tokens,
            sunk=sunk,
            slow_starts=slow_starts,
            recent_rpm=recent_rpm,
            drain_active=drain_active,
            ttft_ms=ttft_ms,
            tps=tps,
            cooldown=cooldown,
        )


        model_route_account_health.additional_properties = d
        return model_route_account_health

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
