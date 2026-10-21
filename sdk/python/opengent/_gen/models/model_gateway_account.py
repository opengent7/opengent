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

from ..models.model_gateway_account_auth_kind import ModelGatewayAccountAuthKind
from ..models.model_gateway_account_status import ModelGatewayAccountStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_account_limits import ModelGatewayAccountLimits





T = TypeVar("T", bound="ModelGatewayAccount")



@_attrs_define
class ModelGatewayAccount:
    """ 
        Attributes:
            id (str):
            provider_id (str):
            account_label (str):
            auth_kind (ModelGatewayAccountAuthKind):
            status (ModelGatewayAccountStatus):
            credential_last4 (str): OpenGent 保存的凭据的末 4 位；外部账户投影为空
            external_account_ref (str): 外部平台的账户引用（外部连接的账户投影）
            limits (ModelGatewayAccountLimits): 账户的调度限制（按账户计，同一账户被多个路由组成员引用时共用）。省略的字段使用平台配置
                `model_gateway.account_max_concurrency` / `account_max_rpm` 的值；0 表示不限。
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            observed_at (Union[Unset, datetime.datetime]): 最近一次从后端观测到账户状态的时间
     """

    id: str
    provider_id: str
    account_label: str
    auth_kind: ModelGatewayAccountAuthKind
    status: ModelGatewayAccountStatus
    credential_last4: str
    external_account_ref: str
    limits: 'ModelGatewayAccountLimits'
    created_at: datetime.datetime
    updated_at: datetime.datetime
    observed_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_account_limits import ModelGatewayAccountLimits
        id = self.id

        provider_id = self.provider_id

        account_label = self.account_label

        auth_kind = self.auth_kind.value

        status = self.status.value

        credential_last4 = self.credential_last4

        external_account_ref = self.external_account_ref

        limits = self.limits.to_dict()

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        observed_at: Union[Unset, str] = UNSET
        if not isinstance(self.observed_at, Unset):
            observed_at = self.observed_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "provider_id": provider_id,
            "account_label": account_label,
            "auth_kind": auth_kind,
            "status": status,
            "credential_last4": credential_last4,
            "external_account_ref": external_account_ref,
            "limits": limits,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if observed_at is not UNSET:
            field_dict["observed_at"] = observed_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_account_limits import ModelGatewayAccountLimits
        d = dict(src_dict)
        id = d.pop("id")

        provider_id = d.pop("provider_id")

        account_label = d.pop("account_label")

        auth_kind = ModelGatewayAccountAuthKind(d.pop("auth_kind"))




        status = ModelGatewayAccountStatus(d.pop("status"))




        credential_last4 = d.pop("credential_last4")

        external_account_ref = d.pop("external_account_ref")

        limits = ModelGatewayAccountLimits.from_dict(d.pop("limits"))




        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _observed_at = d.pop("observed_at", UNSET)
        observed_at: Union[Unset, datetime.datetime]
        if isinstance(_observed_at,  Unset):
            observed_at = UNSET
        else:
            observed_at = isoparse(_observed_at)




        model_gateway_account = cls(
            id=id,
            provider_id=provider_id,
            account_label=account_label,
            auth_kind=auth_kind,
            status=status,
            credential_last4=credential_last4,
            external_account_ref=external_account_ref,
            limits=limits,
            created_at=created_at,
            updated_at=updated_at,
            observed_at=observed_at,
        )


        model_gateway_account.additional_properties = d
        return model_gateway_account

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
