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

from ..models.create_model_gateway_account_request_auth_kind import (
    CreateModelGatewayAccountRequestAuthKind,
)
from ..models.create_model_gateway_account_request_status import (
    CreateModelGatewayAccountRequestStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateModelGatewayAccountRequest")



@_attrs_define
class CreateModelGatewayAccountRequest:
    """ 
        Attributes:
            account_label (str):
            auth_kind (CreateModelGatewayAccountRequestAuthKind): 本阶段只支持 `api_key`
            api_key (str): 上游 API Key；只写不读
            status (Union[Unset, CreateModelGatewayAccountRequestStatus]):
     """

    account_label: str
    auth_kind: CreateModelGatewayAccountRequestAuthKind
    api_key: str
    status: Union[Unset, CreateModelGatewayAccountRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        account_label = self.account_label

        auth_kind = self.auth_kind.value

        api_key = self.api_key

        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "account_label": account_label,
            "auth_kind": auth_kind,
            "api_key": api_key,
        })
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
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




        create_model_gateway_account_request = cls(
            account_label=account_label,
            auth_kind=auth_kind,
            api_key=api_key,
            status=status,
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
