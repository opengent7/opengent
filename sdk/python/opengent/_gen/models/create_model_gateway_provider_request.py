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

from ..models.create_model_gateway_provider_request_conversion import (
    CreateModelGatewayProviderRequestConversion,
)
from ..models.create_model_gateway_provider_request_effort_rounding import (
    CreateModelGatewayProviderRequestEffortRounding,
)
from ..models.create_model_gateway_provider_request_model_sync import (
    CreateModelGatewayProviderRequestModelSync,
)
from ..models.create_model_gateway_provider_request_plugin_key import (
    CreateModelGatewayProviderRequestPluginKey,
)
from ..models.create_model_gateway_provider_request_status import (
    CreateModelGatewayProviderRequestStatus,
)
from ..models.create_model_gateway_provider_request_upstream_provider import (
    CreateModelGatewayProviderRequestUpstreamProvider,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateModelGatewayProviderRequest")



@_attrs_define
class CreateModelGatewayProviderRequest:
    """ 
        Attributes:
            plugin_key (CreateModelGatewayProviderRequestPluginKey):
            name (str):
            conversion (Union[Unset, CreateModelGatewayProviderRequestConversion]): 外部连接的协议转换执行方；省略时由 OpenGent 执行，自有内核只能为
                `opengent` Default: CreateModelGatewayProviderRequestConversion.OPENGENT.
            upstream_provider (Union[Unset, CreateModelGatewayProviderRequestUpstreamProvider]): 自有类型必填
            upstream_base_url (Union[Unset, str]):
            backend_version (Union[Unset, str]):
            inference_base_url (Union[Unset, str]): 外部连接必填
            inference_api_key (Union[Unset, str]): 外部连接必填；只写不读
            management_base_url (Union[Unset, str]):
            management_api_key (Union[Unset, str]): 与 `management_base_url` 同时提供；只写不读，与推理凭据分开保存
            external_scope_ref (Union[Unset, str]):
            status (Union[Unset, CreateModelGatewayProviderRequestStatus]):
            allowed_project_ids (Union[Unset, list[str]]):
            model_sync (Union[Unset, CreateModelGatewayProviderRequestModelSync]): 是否定期同步上游模型列表
            auto_disable_missing (Union[Unset, bool]): 同步时自动停用上游已没有的模型对应的目录条目
            disable_on_empty_list (Union[Unset, bool]): 上游列表为空时也自动停用（需要 `auto_disable_missing` 为 true，否则
                `INVALID_ARGUMENT`；关闭自动停用时一并关闭）
            notify_email (Union[Unset, bool]): 自动停用时另发邮件给租户管理员（需要 `auto_disable_missing` 为 true 且部署配置了邮件，否则
                `INVALID_ARGUMENT`；关闭自动停用时一并关闭）
            effort_rounding (Union[Unset, CreateModelGatewayProviderRequestEffortRounding]): 推理强度的取舍方向覆盖（D-084 第 155 项），见
                `ModelGatewayProvider.effort_rounding`；省略时新建为 `inherit`、修改时不变
     """

    plugin_key: CreateModelGatewayProviderRequestPluginKey
    name: str
    conversion: Union[Unset, CreateModelGatewayProviderRequestConversion] = CreateModelGatewayProviderRequestConversion.OPENGENT
    upstream_provider: Union[Unset, CreateModelGatewayProviderRequestUpstreamProvider] = UNSET
    upstream_base_url: Union[Unset, str] = UNSET
    backend_version: Union[Unset, str] = UNSET
    inference_base_url: Union[Unset, str] = UNSET
    inference_api_key: Union[Unset, str] = UNSET
    management_base_url: Union[Unset, str] = UNSET
    management_api_key: Union[Unset, str] = UNSET
    external_scope_ref: Union[Unset, str] = UNSET
    status: Union[Unset, CreateModelGatewayProviderRequestStatus] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    model_sync: Union[Unset, CreateModelGatewayProviderRequestModelSync] = UNSET
    auto_disable_missing: Union[Unset, bool] = UNSET
    disable_on_empty_list: Union[Unset, bool] = UNSET
    notify_email: Union[Unset, bool] = UNSET
    effort_rounding: Union[Unset, CreateModelGatewayProviderRequestEffortRounding] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        plugin_key = self.plugin_key.value

        name = self.name

        conversion: Union[Unset, str] = UNSET
        if not isinstance(self.conversion, Unset):
            conversion = self.conversion.value


        upstream_provider: Union[Unset, str] = UNSET
        if not isinstance(self.upstream_provider, Unset):
            upstream_provider = self.upstream_provider.value


        upstream_base_url = self.upstream_base_url

        backend_version = self.backend_version

        inference_base_url = self.inference_base_url

        inference_api_key = self.inference_api_key

        management_base_url = self.management_base_url

        management_api_key = self.management_api_key

        external_scope_ref = self.external_scope_ref

        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value


        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        model_sync: Union[Unset, str] = UNSET
        if not isinstance(self.model_sync, Unset):
            model_sync = self.model_sync.value


        auto_disable_missing = self.auto_disable_missing

        disable_on_empty_list = self.disable_on_empty_list

        notify_email = self.notify_email

        effort_rounding: Union[Unset, str] = UNSET
        if not isinstance(self.effort_rounding, Unset):
            effort_rounding = self.effort_rounding.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "plugin_key": plugin_key,
            "name": name,
        })
        if conversion is not UNSET:
            field_dict["conversion"] = conversion
        if upstream_provider is not UNSET:
            field_dict["upstream_provider"] = upstream_provider
        if upstream_base_url is not UNSET:
            field_dict["upstream_base_url"] = upstream_base_url
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if inference_base_url is not UNSET:
            field_dict["inference_base_url"] = inference_base_url
        if inference_api_key is not UNSET:
            field_dict["inference_api_key"] = inference_api_key
        if management_base_url is not UNSET:
            field_dict["management_base_url"] = management_base_url
        if management_api_key is not UNSET:
            field_dict["management_api_key"] = management_api_key
        if external_scope_ref is not UNSET:
            field_dict["external_scope_ref"] = external_scope_ref
        if status is not UNSET:
            field_dict["status"] = status
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if model_sync is not UNSET:
            field_dict["model_sync"] = model_sync
        if auto_disable_missing is not UNSET:
            field_dict["auto_disable_missing"] = auto_disable_missing
        if disable_on_empty_list is not UNSET:
            field_dict["disable_on_empty_list"] = disable_on_empty_list
        if notify_email is not UNSET:
            field_dict["notify_email"] = notify_email
        if effort_rounding is not UNSET:
            field_dict["effort_rounding"] = effort_rounding

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        plugin_key = CreateModelGatewayProviderRequestPluginKey(d.pop("plugin_key"))




        name = d.pop("name")

        _conversion = d.pop("conversion", UNSET)
        conversion: Union[Unset, CreateModelGatewayProviderRequestConversion]
        if isinstance(_conversion,  Unset):
            conversion = UNSET
        else:
            conversion = CreateModelGatewayProviderRequestConversion(_conversion)




        _upstream_provider = d.pop("upstream_provider", UNSET)
        upstream_provider: Union[Unset, CreateModelGatewayProviderRequestUpstreamProvider]
        if isinstance(_upstream_provider,  Unset):
            upstream_provider = UNSET
        else:
            upstream_provider = CreateModelGatewayProviderRequestUpstreamProvider(_upstream_provider)




        upstream_base_url = d.pop("upstream_base_url", UNSET)

        backend_version = d.pop("backend_version", UNSET)

        inference_base_url = d.pop("inference_base_url", UNSET)

        inference_api_key = d.pop("inference_api_key", UNSET)

        management_base_url = d.pop("management_base_url", UNSET)

        management_api_key = d.pop("management_api_key", UNSET)

        external_scope_ref = d.pop("external_scope_ref", UNSET)

        _status = d.pop("status", UNSET)
        status: Union[Unset, CreateModelGatewayProviderRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = CreateModelGatewayProviderRequestStatus(_status)




        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        _model_sync = d.pop("model_sync", UNSET)
        model_sync: Union[Unset, CreateModelGatewayProviderRequestModelSync]
        if isinstance(_model_sync,  Unset):
            model_sync = UNSET
        else:
            model_sync = CreateModelGatewayProviderRequestModelSync(_model_sync)




        auto_disable_missing = d.pop("auto_disable_missing", UNSET)

        disable_on_empty_list = d.pop("disable_on_empty_list", UNSET)

        notify_email = d.pop("notify_email", UNSET)

        _effort_rounding = d.pop("effort_rounding", UNSET)
        effort_rounding: Union[Unset, CreateModelGatewayProviderRequestEffortRounding]
        if isinstance(_effort_rounding,  Unset):
            effort_rounding = UNSET
        else:
            effort_rounding = CreateModelGatewayProviderRequestEffortRounding(_effort_rounding)




        create_model_gateway_provider_request = cls(
            plugin_key=plugin_key,
            name=name,
            conversion=conversion,
            upstream_provider=upstream_provider,
            upstream_base_url=upstream_base_url,
            backend_version=backend_version,
            inference_base_url=inference_base_url,
            inference_api_key=inference_api_key,
            management_base_url=management_base_url,
            management_api_key=management_api_key,
            external_scope_ref=external_scope_ref,
            status=status,
            allowed_project_ids=allowed_project_ids,
            model_sync=model_sync,
            auto_disable_missing=auto_disable_missing,
            disable_on_empty_list=disable_on_empty_list,
            notify_email=notify_email,
            effort_rounding=effort_rounding,
        )


        create_model_gateway_provider_request.additional_properties = d
        return create_model_gateway_provider_request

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
