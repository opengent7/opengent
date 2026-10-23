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
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.model_gateway_provider_conversion import ModelGatewayProviderConversion
from ..models.model_gateway_provider_plugin_key import ModelGatewayProviderPluginKey
from ..models.model_gateway_provider_provider_kind import (
    ModelGatewayProviderProviderKind,
)
from ..models.model_gateway_provider_status import ModelGatewayProviderStatus
from ..models.model_gateway_provider_upstream_provider import (
    ModelGatewayProviderUpstreamProvider,
)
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
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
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



        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()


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
            "created_at": created_at,
            "updated_at": updated_at,
        })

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


        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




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
            created_at=created_at,
            updated_at=updated_at,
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
