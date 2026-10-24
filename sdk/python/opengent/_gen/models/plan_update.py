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





T = TypeVar("T", bound="PlanUpdate")



@_attrs_define
class PlanUpdate:
    """ 
        Attributes:
            name (Union[Unset, str]):
            default_quotas (Union[Unset, Quotas]): 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。
            max_projects (Union[Unset, int]): 项目数上限；0 表示不限
            allow_saas_sandbox (Union[Unset, bool]):
            self_service (Union[Unset, bool]):
            allow_relay (Union[Unset, bool]):
     """

    name: Union[Unset, str] = UNSET
    default_quotas: Union[Unset, 'Quotas'] = UNSET
    max_projects: Union[Unset, int] = UNSET
    allow_saas_sandbox: Union[Unset, bool] = UNSET
    self_service: Union[Unset, bool] = UNSET
    allow_relay: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.quotas import Quotas
        name = self.name

        default_quotas: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.default_quotas, Unset):
            default_quotas = self.default_quotas.to_dict()

        max_projects = self.max_projects

        allow_saas_sandbox = self.allow_saas_sandbox

        self_service = self.self_service

        allow_relay = self.allow_relay


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if default_quotas is not UNSET:
            field_dict["default_quotas"] = default_quotas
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
        name = d.pop("name", UNSET)

        _default_quotas = d.pop("default_quotas", UNSET)
        default_quotas: Union[Unset, Quotas]
        if isinstance(_default_quotas,  Unset):
            default_quotas = UNSET
        else:
            default_quotas = Quotas.from_dict(_default_quotas)




        max_projects = d.pop("max_projects", UNSET)

        allow_saas_sandbox = d.pop("allow_saas_sandbox", UNSET)

        self_service = d.pop("self_service", UNSET)

        allow_relay = d.pop("allow_relay", UNSET)

        plan_update = cls(
            name=name,
            default_quotas=default_quotas,
            max_projects=max_projects,
            allow_saas_sandbox=allow_saas_sandbox,
            self_service=self_service,
            allow_relay=allow_relay,
        )


        plan_update.additional_properties = d
        return plan_update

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
