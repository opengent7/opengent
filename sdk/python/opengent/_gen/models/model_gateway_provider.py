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

from ..models.model_gateway_provider_conversion import ModelGatewayProviderConversion
from ..models.model_gateway_provider_effort_rounding import (
    ModelGatewayProviderEffortRounding,
)
from ..models.model_gateway_provider_model_sync import ModelGatewayProviderModelSync
from ..models.model_gateway_provider_plugin_key import ModelGatewayProviderPluginKey
from ..models.model_gateway_provider_provider_kind import (
    ModelGatewayProviderProviderKind,
)
from ..models.model_gateway_provider_status import ModelGatewayProviderStatus
from ..models.model_gateway_provider_upstream_provider import (
    ModelGatewayProviderUpstreamProvider,
)
from ..models.model_gateway_sync_result import ModelGatewaySyncResult
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayProvider")



@_attrs_define
class ModelGatewayProvider:
    """ 模型网关的自有供应商配置或外部模型网关连接（plan-model-gateway-plugins.md §5.1）。凭据只返回末 4 位。

        Attributes:
            id (str):
            plugin_key (ModelGatewayProviderPluginKey): `opengent` 为自有内核（一方插件），其余为外部 connector
            conversion (ModelGatewayProviderConversion): 协议转换由 OpenGent 在内存中执行，或交给外部后端；自有内核只能为 `opengent` Default:
                ModelGatewayProviderConversion.OPENGENT.
            provider_kind (ModelGatewayProviderProviderKind):
            plugin_version (str): 插件版本；插件目录接入前为空
            name (str):
            upstream_provider (ModelGatewayProviderUpstreamProvider): 自有类型的上游供应商；外部连接为空
            upstream_base_url (str): 自有类型的上游地址；为空表示官方地址
            backend_version (str): 外部后端版本
            inference_base_url (str): 外部连接的推理地址
            inference_key_last4 (str): 外部连接推理凭据的末 4 位；自有类型为空
            management_base_url (str): 外部连接的管理地址；为空表示没有管理连接
            management_key_last4 (str):
            external_scope_ref (str): 外部平台的隔离范围引用（例如专用分组）
            status (ModelGatewayProviderStatus):
            allowed_project_ids (list[str]): 可用的项目；空表示全部项目
            model_sync (ModelGatewayProviderModelSync): 是否定期同步上游模型列表（间隔为部署配置 `model_gateway.model_sync_interval`，默认 6
                小时）；同步不新增目录条目 Default: ModelGatewayProviderModelSync.OFF.
            auto_disable_missing (bool): 同步时把上游已没有的模型对应的目录条目自动停用（上游重新出现时不自动启用） Default: False.
            disable_on_empty_list (bool): 上游列表为空时也按 `auto_disable_missing` 停用全部启用的条目（默认否：空列表更可能是后端分组 / 令牌配置错误）。列表被截断（多于 500
                个）时始终不停用，不可配置 Default: False.
            notify_email (bool): 自动停用时另给租户管理员发邮件（默认否；站内通知始终发送） Default: False.
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            effort_rounding (Union[Unset, ModelGatewayProviderEffortRounding]): 推理强度的取舍方向（D-084 第 155
                项）：上游模型家族不接受客户端的推理强度、两个最近的取值距离相同时，`up` 取较高的（例如
                `glm-5.3-flash` 上 `medium` → `high`），`down` 取较低的（`medium` → `low`，更省 Token、更快）；`inherit`（默认）取平台设置
                `effort_rounding`（默认 `up`）。只影响 OpenGent 做的协议转换，下一个请求即生效。
            last_synced_at (Union[Unset, datetime.datetime]): 最近一次同步尝试的时间（定期或手动）；从未同步时省略
            last_sync_result (Union[Unset, ModelGatewaySyncResult]): 一次模型同步的结果：`ok` 成功；`gateway_unavailable` Gateway
                不可达；其余为读取上游模型列表失败的分类，取值与含义同
                `ModelGatewayConnectionTestResult.error_class`。只有类别，不含上游正文。
     """

    id: str
    plugin_key: ModelGatewayProviderPluginKey
    provider_kind: ModelGatewayProviderProviderKind
    plugin_version: str
    name: str
    upstream_provider: ModelGatewayProviderUpstreamProvider
    upstream_base_url: str
    backend_version: str
    inference_base_url: str
    inference_key_last4: str
    management_base_url: str
    management_key_last4: str
    external_scope_ref: str
    status: ModelGatewayProviderStatus
    allowed_project_ids: list[str]
    created_at: datetime.datetime
    updated_at: datetime.datetime
    conversion: ModelGatewayProviderConversion = ModelGatewayProviderConversion.OPENGENT
    model_sync: ModelGatewayProviderModelSync = ModelGatewayProviderModelSync.OFF
    auto_disable_missing: bool = False
    disable_on_empty_list: bool = False
    notify_email: bool = False
    effort_rounding: Union[Unset, ModelGatewayProviderEffortRounding] = UNSET
    last_synced_at: Union[Unset, datetime.datetime] = UNSET
    last_sync_result: Union[Unset, ModelGatewaySyncResult] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        plugin_key = self.plugin_key.value

        conversion = self.conversion.value

        provider_kind = self.provider_kind.value

        plugin_version = self.plugin_version

        name = self.name

        upstream_provider = self.upstream_provider.value

        upstream_base_url = self.upstream_base_url

        backend_version = self.backend_version

        inference_base_url = self.inference_base_url

        inference_key_last4 = self.inference_key_last4

        management_base_url = self.management_base_url

        management_key_last4 = self.management_key_last4

        external_scope_ref = self.external_scope_ref

        status = self.status.value

        allowed_project_ids = self.allowed_project_ids



        model_sync = self.model_sync.value

        auto_disable_missing = self.auto_disable_missing

        disable_on_empty_list = self.disable_on_empty_list

        notify_email = self.notify_email

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        effort_rounding: Union[Unset, str] = UNSET
        if not isinstance(self.effort_rounding, Unset):
            effort_rounding = self.effort_rounding.value


        last_synced_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_synced_at, Unset):
            last_synced_at = self.last_synced_at.isoformat()

        last_sync_result: Union[Unset, str] = UNSET
        if not isinstance(self.last_sync_result, Unset):
            last_sync_result = self.last_sync_result.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "plugin_key": plugin_key,
            "conversion": conversion,
            "provider_kind": provider_kind,
            "plugin_version": plugin_version,
            "name": name,
            "upstream_provider": upstream_provider,
            "upstream_base_url": upstream_base_url,
            "backend_version": backend_version,
            "inference_base_url": inference_base_url,
            "inference_key_last4": inference_key_last4,
            "management_base_url": management_base_url,
            "management_key_last4": management_key_last4,
            "external_scope_ref": external_scope_ref,
            "status": status,
            "allowed_project_ids": allowed_project_ids,
            "model_sync": model_sync,
            "auto_disable_missing": auto_disable_missing,
            "disable_on_empty_list": disable_on_empty_list,
            "notify_email": notify_email,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if effort_rounding is not UNSET:
            field_dict["effort_rounding"] = effort_rounding
        if last_synced_at is not UNSET:
            field_dict["last_synced_at"] = last_synced_at
        if last_sync_result is not UNSET:
            field_dict["last_sync_result"] = last_sync_result

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        plugin_key = ModelGatewayProviderPluginKey(d.pop("plugin_key"))




        conversion = ModelGatewayProviderConversion(d.pop("conversion"))




        provider_kind = ModelGatewayProviderProviderKind(d.pop("provider_kind"))




        plugin_version = d.pop("plugin_version")

        name = d.pop("name")

        upstream_provider = ModelGatewayProviderUpstreamProvider(d.pop("upstream_provider"))




        upstream_base_url = d.pop("upstream_base_url")

        backend_version = d.pop("backend_version")

        inference_base_url = d.pop("inference_base_url")

        inference_key_last4 = d.pop("inference_key_last4")

        management_base_url = d.pop("management_base_url")

        management_key_last4 = d.pop("management_key_last4")

        external_scope_ref = d.pop("external_scope_ref")

        status = ModelGatewayProviderStatus(d.pop("status"))




        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        model_sync = ModelGatewayProviderModelSync(d.pop("model_sync"))




        auto_disable_missing = d.pop("auto_disable_missing")

        disable_on_empty_list = d.pop("disable_on_empty_list")

        notify_email = d.pop("notify_email")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _effort_rounding = d.pop("effort_rounding", UNSET)
        effort_rounding: Union[Unset, ModelGatewayProviderEffortRounding]
        if isinstance(_effort_rounding,  Unset):
            effort_rounding = UNSET
        else:
            effort_rounding = ModelGatewayProviderEffortRounding(_effort_rounding)




        _last_synced_at = d.pop("last_synced_at", UNSET)
        last_synced_at: Union[Unset, datetime.datetime]
        if isinstance(_last_synced_at,  Unset):
            last_synced_at = UNSET
        else:
            last_synced_at = isoparse(_last_synced_at)




        _last_sync_result = d.pop("last_sync_result", UNSET)
        last_sync_result: Union[Unset, ModelGatewaySyncResult]
        if isinstance(_last_sync_result,  Unset):
            last_sync_result = UNSET
        else:
            last_sync_result = ModelGatewaySyncResult(_last_sync_result)




        model_gateway_provider = cls(
            id=id,
            plugin_key=plugin_key,
            conversion=conversion,
            provider_kind=provider_kind,
            plugin_version=plugin_version,
            name=name,
            upstream_provider=upstream_provider,
            upstream_base_url=upstream_base_url,
            backend_version=backend_version,
            inference_base_url=inference_base_url,
            inference_key_last4=inference_key_last4,
            management_base_url=management_base_url,
            management_key_last4=management_key_last4,
            external_scope_ref=external_scope_ref,
            status=status,
            allowed_project_ids=allowed_project_ids,
            model_sync=model_sync,
            auto_disable_missing=auto_disable_missing,
            disable_on_empty_list=disable_on_empty_list,
            notify_email=notify_email,
            created_at=created_at,
            updated_at=updated_at,
            effort_rounding=effort_rounding,
            last_synced_at=last_synced_at,
            last_sync_result=last_sync_result,
        )


        model_gateway_provider.additional_properties = d
        return model_gateway_provider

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
