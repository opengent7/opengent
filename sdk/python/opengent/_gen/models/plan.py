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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.quotas import Quotas





T = TypeVar("T", bound="Plan")



@_attrs_define
class Plan:
    """ 
        Attributes:
            id (str):
            key (str):
            name (str):
            default_quotas (Quotas): 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。
            is_default (bool):
            max_projects (Union[Unset, int]): 项目数上限；缺省表示不限
            allow_saas_sandbox (Union[Unset, bool]): 是否允许本套餐的租户接入 SaaS 托管的沙箱平台（需求文档 §8.8.4，默认关闭）
            self_service (Union[Unset, bool]): 租户管理员可以自行切换到本套餐（需求文档 §6.8.4，M5 T4；不涉及计费）
            allow_relay (Union[Unset, bool]): 本套餐的租户管理员可以为沙箱目标选择公网中继（只在中继设置 `platform_entry_chooser=by_plan` 时生效，默认关闭）
     """

    id: str
    key: str
    name: str
    default_quotas: 'Quotas'
    is_default: bool
    max_projects: Union[Unset, int] = UNSET
    allow_saas_sandbox: Union[Unset, bool] = UNSET
    self_service: Union[Unset, bool] = UNSET
    allow_relay: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.quotas import Quotas
        id = self.id

        key = self.key

        name = self.name

        default_quotas = self.default_quotas.to_dict()

        is_default = self.is_default

        max_projects = self.max_projects

        allow_saas_sandbox = self.allow_saas_sandbox

        self_service = self.self_service

        allow_relay = self.allow_relay


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "key": key,
            "name": name,
            "default_quotas": default_quotas,
            "is_default": is_default,
        })
        if max_projects is not UNSET:
            field_dict["max_projects"] = max_projects
        if allow_saas_sandbox is not UNSET:
            field_dict["allow_saas_sandbox"] = allow_saas_sandbox
        if self_service is not UNSET:
            field_dict["self_service"] = self_service
        if allow_relay is not UNSET:
            field_dict["allow_relay"] = allow_relay

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.quotas import Quotas
        d = dict(src_dict)
        id = d.pop("id")

        key = d.pop("key")

        name = d.pop("name")

        default_quotas = Quotas.from_dict(d.pop("default_quotas"))




        is_default = d.pop("is_default")

        max_projects = d.pop("max_projects", UNSET)

        allow_saas_sandbox = d.pop("allow_saas_sandbox", UNSET)

        self_service = d.pop("self_service", UNSET)

        allow_relay = d.pop("allow_relay", UNSET)

        plan = cls(
            id=id,
            key=key,
            name=name,
            default_quotas=default_quotas,
            is_default=is_default,
            max_projects=max_projects,
            allow_saas_sandbox=allow_saas_sandbox,
            self_service=self_service,
            allow_relay=allow_relay,
        )


        plan.additional_properties = d
        return plan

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
