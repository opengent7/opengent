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

from ..models.model_gateway_backend_quota_key_status import (
  ModelGatewayBackendQuotaKeyStatus,
)
from ..models.model_gateway_backend_quota_scope import ModelGatewayBackendQuotaScope
from ..models.model_gateway_backend_quota_unit import ModelGatewayBackendQuotaUnit
from ..models.model_gateway_backend_report_source import ModelGatewayBackendReportSource
from ..models.model_gateway_backend_report_warnings_item import (
  ModelGatewayBackendReportWarningsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_account_quota import ModelGatewayAccountQuota
  from ..models.model_gateway_quota_window import ModelGatewayQuotaWindow





T = TypeVar("T", bound="ModelGatewayBackendQuota")



@_attrs_define
class ModelGatewayBackendQuota:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            scope (ModelGatewayBackendQuotaScope): 额度归属：推理令牌（New API）、推理 Key、分组订阅、后端用户的钱包余额（Sub2API；New API 的
                `user_quota`）、后端各上游账户的水位（CLIProxyAPI，`accounts`）
            unit (ModelGatewayBackendQuotaUnit): 原始单位：New API 额度点数（受其 QuotaPerUnit
                与倍率影响，不是货币）、美元、上游响应头的原始水位信号（`signals`，不是金额）
            unlimited (bool):
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            limit (Union[Unset, str]):
            used (Union[Unset, str]):
            remaining (Union[Unset, str]):
            expires_at (Union[Unset, datetime.datetime]):
            key_status (Union[Unset, ModelGatewayBackendQuotaKeyStatus]):
            windows (Union[Unset, list['ModelGatewayQuotaWindow']]):
            accounts (Union[Unset, list['ModelGatewayAccountQuota']]): 后端各上游账户观察到的额度水位（CLIProxyAPI，dedicated；只有有观察的账户），最多
                500 个
            accounts_truncated (Union[Unset, bool]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    scope: ModelGatewayBackendQuotaScope
    unit: ModelGatewayBackendQuotaUnit
    unlimited: bool
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    limit: Union[Unset, str] = UNSET
    used: Union[Unset, str] = UNSET
    remaining: Union[Unset, str] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    key_status: Union[Unset, ModelGatewayBackendQuotaKeyStatus] = UNSET
    windows: Union[Unset, list['ModelGatewayQuotaWindow']] = UNSET
    accounts: Union[Unset, list['ModelGatewayAccountQuota']] = UNSET
    accounts_truncated: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_account_quota import ModelGatewayAccountQuota
        from ..models.model_gateway_quota_window import ModelGatewayQuotaWindow
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        scope = self.scope.value

        unit = self.unit.value

        unlimited = self.unlimited

        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        limit = self.limit

        used = self.used

        remaining = self.remaining

        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        key_status: Union[Unset, str] = UNSET
        if not isinstance(self.key_status, Unset):
            key_status = self.key_status.value


        windows: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.windows, Unset):
            windows = []
            for windows_item_data in self.windows:
                windows_item = windows_item_data.to_dict()
                windows.append(windows_item)



        accounts: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.accounts, Unset):
            accounts = []
            for accounts_item_data in self.accounts:
                accounts_item = accounts_item_data.to_dict()
                accounts.append(accounts_item)



        accounts_truncated = self.accounts_truncated


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "scope": scope,
            "unit": unit,
            "unlimited": unlimited,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if limit is not UNSET:
            field_dict["limit"] = limit
        if used is not UNSET:
            field_dict["used"] = used
        if remaining is not UNSET:
            field_dict["remaining"] = remaining
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if key_status is not UNSET:
            field_dict["key_status"] = key_status
        if windows is not UNSET:
            field_dict["windows"] = windows
        if accounts is not UNSET:
            field_dict["accounts"] = accounts
        if accounts_truncated is not UNSET:
            field_dict["accounts_truncated"] = accounts_truncated

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_account_quota import ModelGatewayAccountQuota
        from ..models.model_gateway_quota_window import ModelGatewayQuotaWindow
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        scope = ModelGatewayBackendQuotaScope(d.pop("scope"))




        unit = ModelGatewayBackendQuotaUnit(d.pop("unit"))




        unlimited = d.pop("unlimited")

        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        limit = d.pop("limit", UNSET)

        used = d.pop("used", UNSET)

        remaining = d.pop("remaining", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        _key_status = d.pop("key_status", UNSET)
        key_status: Union[Unset, ModelGatewayBackendQuotaKeyStatus]
        if isinstance(_key_status,  Unset):
            key_status = UNSET
        else:
            key_status = ModelGatewayBackendQuotaKeyStatus(_key_status)




        windows = []
        _windows = d.pop("windows", UNSET)
        for windows_item_data in (_windows or []):
            windows_item = ModelGatewayQuotaWindow.from_dict(windows_item_data)



            windows.append(windows_item)


        accounts = []
        _accounts = d.pop("accounts", UNSET)
        for accounts_item_data in (_accounts or []):
            accounts_item = ModelGatewayAccountQuota.from_dict(accounts_item_data)



            accounts.append(accounts_item)


        accounts_truncated = d.pop("accounts_truncated", UNSET)

        model_gateway_backend_quota = cls(
            source=source,
            observed_at=observed_at,
            scope=scope,
            unit=unit,
            unlimited=unlimited,
            backend_version=backend_version,
            warnings=warnings,
            limit=limit,
            used=used,
            remaining=remaining,
            expires_at=expires_at,
            key_status=key_status,
            windows=windows,
            accounts=accounts,
            accounts_truncated=accounts_truncated,
        )


        model_gateway_backend_quota.additional_properties = d
        return model_gateway_backend_quota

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
