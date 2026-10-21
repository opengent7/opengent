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

from ..models.update_model_gateway_account_request_status import (
    UpdateModelGatewayAccountRequestStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateModelGatewayAccountRequest")



@_attrs_define
class UpdateModelGatewayAccountRequest:
    """ 
        Attributes:
            account_label (Union[Unset, str]):
            api_key (Union[Unset, str]): 轮换上游 API Key
            status (Union[Unset, UpdateModelGatewayAccountRequestStatus]):
     """

    account_label: Union[Unset, str] = UNSET
    api_key: Union[Unset, str] = UNSET
    status: Union[Unset, UpdateModelGatewayAccountRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        account_label = self.account_label

        api_key = self.api_key

        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if account_label is not UNSET:
            field_dict["account_label"] = account_label
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        account_label = d.pop("account_label", UNSET)

        api_key = d.pop("api_key", UNSET)

        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateModelGatewayAccountRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateModelGatewayAccountRequestStatus(_status)




        update_model_gateway_account_request = cls(
            account_label=account_label,
            api_key=api_key,
            status=status,
        )


        update_model_gateway_account_request.additional_properties = d
        return update_model_gateway_account_request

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
