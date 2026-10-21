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

from ..models.create_model_gateway_account_request_auth_kind import (
  CreateModelGatewayAccountRequestAuthKind,
)
from ..models.create_model_gateway_account_request_status import (
  CreateModelGatewayAccountRequestStatus,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_account_limits import ModelGatewayAccountLimits





T = TypeVar("T", bound="CreateModelGatewayAccountRequest")



@_attrs_define
class CreateModelGatewayAccountRequest:
    """ 
        Attributes:
            account_label (str):
            auth_kind (CreateModelGatewayAccountRequestAuthKind): 本阶段只支持 `api_key`
            api_key (str): 上游 API Key；只写不读
            status (Union[Unset, CreateModelGatewayAccountRequestStatus]):
            limits (Union[Unset, ModelGatewayAccountLimits]): 账户的调度限制（按账户计，同一账户被多个路由组成员引用时共用）。省略的字段使用平台配置
                `model_gateway.account_max_concurrency` / `account_max_rpm` 的值；0 表示不限。
     """

    account_label: str
    auth_kind: CreateModelGatewayAccountRequestAuthKind
    api_key: str
    status: Union[Unset, CreateModelGatewayAccountRequestStatus] = UNSET
    limits: Union[Unset, 'ModelGatewayAccountLimits'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_account_limits import ModelGatewayAccountLimits
        account_label = self.account_label

        auth_kind = self.auth_kind.value

        api_key = self.api_key

        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value


        limits: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.limits, Unset):
            limits = self.limits.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "account_label": account_label,
            "auth_kind": auth_kind,
            "api_key": api_key,
        })
        if status is not UNSET:
            field_dict["status"] = status
        if limits is not UNSET:
            field_dict["limits"] = limits

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_account_limits import ModelGatewayAccountLimits
        d = dict(src_dict)
        account_label = d.pop("account_label")

        auth_kind = CreateModelGatewayAccountRequestAuthKind(d.pop("auth_kind"))




        api_key = d.pop("api_key")

        _status = d.pop("status", UNSET)
        status: Union[Unset, CreateModelGatewayAccountRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = CreateModelGatewayAccountRequestStatus(_status)




        _limits = d.pop("limits", UNSET)
        limits: Union[Unset, ModelGatewayAccountLimits]
        if isinstance(_limits,  Unset):
            limits = UNSET
        else:
            limits = ModelGatewayAccountLimits.from_dict(_limits)




        create_model_gateway_account_request = cls(
            account_label=account_label,
            auth_kind=auth_kind,
            api_key=api_key,
            status=status,
            limits=limits,
        )


        create_model_gateway_account_request.additional_properties = d
        return create_model_gateway_account_request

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
