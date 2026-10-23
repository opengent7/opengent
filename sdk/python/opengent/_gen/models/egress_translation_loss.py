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

from ..models.egress_translation_loss_code import EgressTranslationLossCode
from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressTranslationLoss")



@_attrs_define
class EgressTranslationLoss:
    """ 一类翻译损失。`dropped=true` 表示受影响的规则没有下发（实例失去这部分访问），否则规则已下发但语义与 Gateway 的判定不完全相同。
    `code`：`port_not_enforced`（平台的域名规则不分端口）、`port_unreachable`（部分端口平台不能按域名匹配）、`plain_http_unsupported`
    （平台只按 TLS SNI 匹配，明文 HTTP 不可达）、`cidr_ports`（平台的 CIDR 规则不分端口，CIDR 放行一律丢弃）、`deny_not_expressible`
    （拒绝规则落在放行之内而平台不能优先拒绝，丢弃该放行）、`wildcard_includes_apex`（平台的 `*.x.com` 同时放行 `x.com`）、
    `wildcard_unsupported`、`domain_unsupported`、`private_not_supported`（放行私有地址段）、`ipv6_unsupported`、`metadata_host`
    （通配可能匹配云元数据主机名）、`dns_resolver_open`（列出域名时平台完全放行一个公共解析器，可经 DNS 外传少量数据）、`rule_invalid`。

        Attributes:
            code (EgressTranslationLossCode):
            dropped (bool):
            rules (list[str]): 受影响的规则（`域名` 或 `CIDR`，端口不是默认的 80、443 时加 `:端口`）
     """

    code: EgressTranslationLossCode
    dropped: bool
    rules: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        code = self.code.value

        dropped = self.dropped

        rules = self.rules




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "code": code,
            "dropped": dropped,
            "rules": rules,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        code = EgressTranslationLossCode(d.pop("code"))




        dropped = d.pop("dropped")

        rules = cast(list[str], d.pop("rules"))


        egress_translation_loss = cls(
            code=code,
            dropped=dropped,
            rules=rules,
        )


        egress_translation_loss.additional_properties = d
        return egress_translation_loss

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
