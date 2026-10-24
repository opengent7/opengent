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

from ..models.model_gateway_backend_report_source import ModelGatewayBackendReportSource
from ..models.model_gateway_backend_report_warnings_item import (
  ModelGatewayBackendReportWarningsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_backend_account import ModelGatewayBackendAccount





T = TypeVar("T", bound="ModelGatewayBackendAccounts")



@_attrs_define
class ModelGatewayBackendAccounts:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            accounts (list['ModelGatewayBackendAccount']): 最多 500 个
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            truncated (Union[Unset, bool]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    accounts: list['ModelGatewayBackendAccount']
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    truncated: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_backend_account import ModelGatewayBackendAccount
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        accounts = []
        for accounts_item_data in self.accounts:
            accounts_item = accounts_item_data.to_dict()
            accounts.append(accounts_item)



        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        truncated = self.truncated


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "accounts": accounts,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if truncated is not UNSET:
            field_dict["truncated"] = truncated

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_backend_account import ModelGatewayBackendAccount
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        accounts = []
        _accounts = d.pop("accounts")
        for accounts_item_data in (_accounts):
            accounts_item = ModelGatewayBackendAccount.from_dict(accounts_item_data)



            accounts.append(accounts_item)


        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        truncated = d.pop("truncated", UNSET)

        model_gateway_backend_accounts = cls(
            source=source,
            observed_at=observed_at,
            accounts=accounts,
            backend_version=backend_version,
            warnings=warnings,
            truncated=truncated,
        )


        model_gateway_backend_accounts.additional_properties = d
        return model_gateway_backend_accounts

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
