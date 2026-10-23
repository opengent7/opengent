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

from ..models.egress_translation_error import EgressTranslationError
from ..models.sandbox_egress_mode import SandboxEgressMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.egress_translation_loss import EgressTranslationLoss





T = TypeVar("T", bound="EgressTranslation")



@_attrs_define
class EgressTranslation:
    """ 沙箱目标的原生出站策略预览（M7-6，`getTargetEgressTranslation`）

        Attributes:
            egress_mode (SandboxEgressMode): 沙箱目标的出站方式（M7-6，plan-m7-sandbox-drivers.md 第五节）。`tunnel`（默认）：出站经实例主动隧道交给 Gateway
                判定，规则、审批与
                拦截记录全部可用。`platform`：出站规则翻译为沙箱平台的原生策略、直连互联网（不占 Gateway 带宽），只对 `egress_modes` 含 `platform`
                的驱动开放；平台不报告被拦截的连接，拦截记录与"从拦截记录申请放行"不可用，不能精确表达的规则按"失败即收紧"丢弃或收窄
                （`getTargetEgressTranslation`）。规则收紧 60 秒内没能下发到平台时实例改为只放行平台地址（实例警告 `egress_policy_fallback`），
                仍失败则停止实例（`egress_policy_unenforced`）。
            supported (bool): 驱动能否下发原生出站策略（不能时只能使用 `tunnel`，其余字段为空）
            platform_addresses (list[str]): 总是放行的平台地址（注册服务、Tunnel Hub、凭据代换端点，`host:port`）
            allow_domains (list[str]): 放行的域名（精确或 `*.` 通配，匹配语义按平台）
            deny_cidrs (list[str]): 拒绝的网段（平台的拒绝优先于放行时总是包含云元数据、私有与链路本地网段）
            deny_domains (list[str]): 拒绝的域名（只有支持域名拒绝的平台）
            losses (list['EgressTranslationLoss']):
            max_rules (int): 平台的策略条数上限，0 表示不限
            error (Union[Unset, EgressTranslationError]): 非空表示整个策略不能下发
     """

    egress_mode: SandboxEgressMode
    supported: bool
    platform_addresses: list[str]
    allow_domains: list[str]
    deny_cidrs: list[str]
    deny_domains: list[str]
    losses: list['EgressTranslationLoss']
    max_rules: int
    error: Union[Unset, EgressTranslationError] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.egress_translation_loss import EgressTranslationLoss
        egress_mode = self.egress_mode.value

        supported = self.supported

        platform_addresses = self.platform_addresses



        allow_domains = self.allow_domains



        deny_cidrs = self.deny_cidrs



        deny_domains = self.deny_domains



        losses = []
        for losses_item_data in self.losses:
            losses_item = losses_item_data.to_dict()
            losses.append(losses_item)



        max_rules = self.max_rules

        error: Union[Unset, str] = UNSET
        if not isinstance(self.error, Unset):
            error = self.error.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "egress_mode": egress_mode,
            "supported": supported,
            "platform_addresses": platform_addresses,
            "allow_domains": allow_domains,
            "deny_cidrs": deny_cidrs,
            "deny_domains": deny_domains,
            "losses": losses,
            "max_rules": max_rules,
        })
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.egress_translation_loss import EgressTranslationLoss
        d = dict(src_dict)
        egress_mode = SandboxEgressMode(d.pop("egress_mode"))




        supported = d.pop("supported")

        platform_addresses = cast(list[str], d.pop("platform_addresses"))


        allow_domains = cast(list[str], d.pop("allow_domains"))


        deny_cidrs = cast(list[str], d.pop("deny_cidrs"))


        deny_domains = cast(list[str], d.pop("deny_domains"))


        losses = []
        _losses = d.pop("losses")
        for losses_item_data in (_losses):
            losses_item = EgressTranslationLoss.from_dict(losses_item_data)



            losses.append(losses_item)


        max_rules = d.pop("max_rules")

        _error = d.pop("error", UNSET)
        error: Union[Unset, EgressTranslationError]
        if isinstance(_error,  Unset):
            error = UNSET
        else:
            error = EgressTranslationError(_error)




        egress_translation = cls(
            egress_mode=egress_mode,
            supported=supported,
            platform_addresses=platform_addresses,
            allow_domains=allow_domains,
            deny_cidrs=deny_cidrs,
            deny_domains=deny_domains,
            losses=losses,
            max_rules=max_rules,
            error=error,
        )


        egress_translation.additional_properties = d
        return egress_translation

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
