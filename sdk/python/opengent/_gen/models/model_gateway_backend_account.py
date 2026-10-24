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

from ..models.model_gateway_backend_account_status import (
    ModelGatewayBackendAccountStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayBackendAccount")



@_attrs_define
class ModelGatewayBackendAccount:
    """ 后端的一个上游账户 / 渠道（只有白名单字段，产品决定 161）：`id` 是后端账户 ID 的摘要，`label` 是脱敏后的名称；邮箱、project_id、
    id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址都不返回。

        Attributes:
            id (str):
            status (ModelGatewayBackendAccountStatus):
            label (Union[Unset, str]):
            provider (Union[Unset, str]): 供应商 / 平台（CLIProxyAPI 的 provider、Sub2API 的 platform、New API 的渠道类型）
            type_ (Union[Unset, str]): 账户类型（CLIProxyAPI 的 `oauth` / `api_key`、Sub2API 的 type）
            schedulable (Union[Unset, bool]):
            next_retry_after (Union[Unset, datetime.datetime]):
            rate_limit_reset_at (Union[Unset, datetime.datetime]):
            overload_until (Union[Unset, datetime.datetime]):
            last_refresh_at (Union[Unset, datetime.datetime]):
            expires_at (Union[Unset, datetime.datetime]):
            success_requests (Union[Unset, int]): 后端进程启动以来经该账户成功的请求数（CLIProxyAPI）
            failed_requests (Union[Unset, int]):
            groups (Union[Unset, list[str]]): 账户所属的后端分组（New API 渠道）
     """

    id: str
    status: ModelGatewayBackendAccountStatus
    label: Union[Unset, str] = UNSET
    provider: Union[Unset, str] = UNSET
    type_: Union[Unset, str] = UNSET
    schedulable: Union[Unset, bool] = UNSET
    next_retry_after: Union[Unset, datetime.datetime] = UNSET
    rate_limit_reset_at: Union[Unset, datetime.datetime] = UNSET
    overload_until: Union[Unset, datetime.datetime] = UNSET
    last_refresh_at: Union[Unset, datetime.datetime] = UNSET
    expires_at: Union[Unset, datetime.datetime] = UNSET
    success_requests: Union[Unset, int] = UNSET
    failed_requests: Union[Unset, int] = UNSET
    groups: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        status = self.status.value

        label = self.label

        provider = self.provider

        type_ = self.type_

        schedulable = self.schedulable

        next_retry_after: Union[Unset, str] = UNSET
        if not isinstance(self.next_retry_after, Unset):
            next_retry_after = self.next_retry_after.isoformat()

        rate_limit_reset_at: Union[Unset, str] = UNSET
        if not isinstance(self.rate_limit_reset_at, Unset):
            rate_limit_reset_at = self.rate_limit_reset_at.isoformat()

        overload_until: Union[Unset, str] = UNSET
        if not isinstance(self.overload_until, Unset):
            overload_until = self.overload_until.isoformat()

        last_refresh_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_refresh_at, Unset):
            last_refresh_at = self.last_refresh_at.isoformat()

        expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        success_requests = self.success_requests

        failed_requests = self.failed_requests

        groups: Union[Unset, list[str]] = UNSET
        if not isinstance(self.groups, Unset):
            groups = self.groups




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "status": status,
        })
        if label is not UNSET:
            field_dict["label"] = label
        if provider is not UNSET:
            field_dict["provider"] = provider
        if type_ is not UNSET:
            field_dict["type"] = type_
        if schedulable is not UNSET:
            field_dict["schedulable"] = schedulable
        if next_retry_after is not UNSET:
            field_dict["next_retry_after"] = next_retry_after
        if rate_limit_reset_at is not UNSET:
            field_dict["rate_limit_reset_at"] = rate_limit_reset_at
        if overload_until is not UNSET:
            field_dict["overload_until"] = overload_until
        if last_refresh_at is not UNSET:
            field_dict["last_refresh_at"] = last_refresh_at
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if success_requests is not UNSET:
            field_dict["success_requests"] = success_requests
        if failed_requests is not UNSET:
            field_dict["failed_requests"] = failed_requests
        if groups is not UNSET:
            field_dict["groups"] = groups

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        status = ModelGatewayBackendAccountStatus(d.pop("status"))




        label = d.pop("label", UNSET)

        provider = d.pop("provider", UNSET)

        type_ = d.pop("type", UNSET)

        schedulable = d.pop("schedulable", UNSET)

        _next_retry_after = d.pop("next_retry_after", UNSET)
        next_retry_after: Union[Unset, datetime.datetime]
        if isinstance(_next_retry_after,  Unset):
            next_retry_after = UNSET
        else:
            next_retry_after = isoparse(_next_retry_after)




        _rate_limit_reset_at = d.pop("rate_limit_reset_at", UNSET)
        rate_limit_reset_at: Union[Unset, datetime.datetime]
        if isinstance(_rate_limit_reset_at,  Unset):
            rate_limit_reset_at = UNSET
        else:
            rate_limit_reset_at = isoparse(_rate_limit_reset_at)




        _overload_until = d.pop("overload_until", UNSET)
        overload_until: Union[Unset, datetime.datetime]
        if isinstance(_overload_until,  Unset):
            overload_until = UNSET
        else:
            overload_until = isoparse(_overload_until)




        _last_refresh_at = d.pop("last_refresh_at", UNSET)
        last_refresh_at: Union[Unset, datetime.datetime]
        if isinstance(_last_refresh_at,  Unset):
            last_refresh_at = UNSET
        else:
            last_refresh_at = isoparse(_last_refresh_at)




        _expires_at = d.pop("expires_at", UNSET)
        expires_at: Union[Unset, datetime.datetime]
        if isinstance(_expires_at,  Unset):
            expires_at = UNSET
        else:
            expires_at = isoparse(_expires_at)




        success_requests = d.pop("success_requests", UNSET)

        failed_requests = d.pop("failed_requests", UNSET)

        groups = cast(list[str], d.pop("groups", UNSET))


        model_gateway_backend_account = cls(
            id=id,
            status=status,
            label=label,
            provider=provider,
            type_=type_,
            schedulable=schedulable,
            next_retry_after=next_retry_after,
            rate_limit_reset_at=rate_limit_reset_at,
            overload_until=overload_until,
            last_refresh_at=last_refresh_at,
            expires_at=expires_at,
            success_requests=success_requests,
            failed_requests=failed_requests,
            groups=groups,
        )


        model_gateway_backend_account.additional_properties = d
        return model_gateway_backend_account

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
