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

from ..models.model_gateway_management_error_class import (
  ModelGatewayManagementErrorClass,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_backend_quota import ModelGatewayBackendQuota





T = TypeVar("T", bound="ModelGatewayExternalQuota")



@_attrs_define
class ModelGatewayExternalQuota:
    """ 
        Attributes:
            ok (bool):
            checked_at (datetime.datetime):
            error_class (Union[Unset, ModelGatewayManagementErrorClass]):
                管理读取失败的分类（只有类别）：连接测试的分类之外，`management_not_configured` 需要管理凭据而连接没有、`management_forbidden` 后端拒绝
                凭据（之后同一凭据熔断，直到凭据被更新）、`isolation_required` 需要 self / dedicated 级别而连接不满足隔离条件、`backend_precondition`
                后端前置条件未满足（如 Sub2API 合规确认）。
            quota (Union[Unset, ModelGatewayBackendQuota]):
     """

    ok: bool
    checked_at: datetime.datetime
    error_class: Union[Unset, ModelGatewayManagementErrorClass] = UNSET
    quota: Union[Unset, 'ModelGatewayBackendQuota'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_backend_quota import ModelGatewayBackendQuota
        ok = self.ok

        checked_at = self.checked_at.isoformat()

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value


        quota: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.quota, Unset):
            quota = self.quota.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "checked_at": checked_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class
        if quota is not UNSET:
            field_dict["quota"] = quota

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_backend_quota import ModelGatewayBackendQuota
        d = dict(src_dict)
        ok = d.pop("ok")

        checked_at = isoparse(d.pop("checked_at"))




        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, ModelGatewayManagementErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = ModelGatewayManagementErrorClass(_error_class)




        _quota = d.pop("quota", UNSET)
        quota: Union[Unset, ModelGatewayBackendQuota]
        if isinstance(_quota,  Unset):
            quota = UNSET
        else:
            quota = ModelGatewayBackendQuota.from_dict(_quota)




        model_gateway_external_quota = cls(
            ok=ok,
            checked_at=checked_at,
            error_class=error_class,
            quota=quota,
        )


        model_gateway_external_quota.additional_properties = d
        return model_gateway_external_quota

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
