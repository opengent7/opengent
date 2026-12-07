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

from ..models.update_model_gateway_provider_request_auth_header import (
    UpdateModelGatewayProviderRequestAuthHeader,
)
from ..models.update_model_gateway_provider_request_base_api import (
    UpdateModelGatewayProviderRequestBaseApi,
)
from ..models.update_model_gateway_provider_request_conversion import (
    UpdateModelGatewayProviderRequestConversion,
)
from ..models.update_model_gateway_provider_request_effort_rounding import (
    UpdateModelGatewayProviderRequestEffortRounding,
)
from ..models.update_model_gateway_provider_request_management_scope import (
    UpdateModelGatewayProviderRequestManagementScope,
)
from ..models.update_model_gateway_provider_request_model_sync import (
    UpdateModelGatewayProviderRequestModelSync,
)
from ..models.update_model_gateway_provider_request_reconcile_scope import (
    UpdateModelGatewayProviderRequestReconcileScope,
)
from ..models.update_model_gateway_provider_request_status import (
    UpdateModelGatewayProviderRequestStatus,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateModelGatewayProviderRequest")



@_attrs_define
class UpdateModelGatewayProviderRequest:
    """ 
        Attributes:
            conversion (Union[Unset, UpdateModelGatewayProviderRequestConversion]): 外部连接的协议转换执行方；省略时保持不变，自有内核只能为 `opengent`
            name (Union[Unset, str]):
            upstream_base_url (Union[Unset, str]):
            base_api (Union[Unset, UpdateModelGatewayProviderRequestBaseApi]): 自有类型主协议页签（D-124）
            chat_base_url (Union[Unset, str]): 自有类型的 OpenAI Chat 独立基址（设为空串清除，D-124）
            responses_base_url (Union[Unset, str]): 自有类型的 OpenAI Responses 独立基址（设为空串清除，D-124）
            anthropic_base_url (Union[Unset, str]): 自有类型的 Anthropic Messages 独立基址（设为空串清除，D-124）
            models_url (Union[Unset, str]): 自定义上游模型列表地址（设为空串清除，D-124）
            auth_header (Union[Unset, UpdateModelGatewayProviderRequestAuthHeader]): 自有类型的认证头模式（D-124）
            fetch_models (Union[Unset, bool]): 是否允许拉取与同步上游模型列表（D-124）
            backend_version (Union[Unset, str]):
            inference_base_url (Union[Unset, str]):
            inference_api_key (Union[Unset, str]):
            management_base_url (Union[Unset, str]): 设为空串（且不提供 `management_api_key`）即移除管理连接
            management_api_key (Union[Unset, str]):
            external_scope_ref (Union[Unset, str]):
            management_scope (Union[Unset, UpdateModelGatewayProviderRequestManagementScope]): 管理凭据申请的级别（plan
                §6.1.1）。`none`（新建时省略即为此值）只用推理凭据；`self` 需要插件提供 self 级别（New API）、管理连接
                （`management_base_url` 与 `management_api_key`，New API 普通用户的 PAT）与 `external_scope_ref`（该用户的 ID 或用户名），保存后
                经 Gateway 探测凭据所属的用户，一致且不是管理员 / root 时连接才具备 self 级别；`dedicated` 是后端的全局管理凭据（CLIProxyAPI 管理密钥、
                Sub2API Admin API Key、New API 管理员 PAT），需要插件提供 dedicated 级别、管理连接、平台为该插件打开"允许专属管理"（否则
                `MODEL_GATEWAY_DEDICATED_NOT_ALLOWED`）、`dedicated_attestation` 等于连接名、连接不指向平台自带的 Sub2API 且没有其他租户的连接指向
                同一后端（跨租户唯一性检查，只给出是否冲突：`MODEL_GATEWAY_BACKEND_SHARED`）；Sub2API 另需 `external_scope_ref` 为连接分组的数字 ID。
                保存后同样经 Gateway 探测。修改时省略保持不变。
            dedicated_attestation (Union[Unset, str]): 申请 `dedicated` 时租户管理员输入的连接名，确认该后端只服务本租户（记录确认人与时间）。新申请 dedicated，或
                dedicated 连接修改推理 /
                管理地址时必填且须与连接名相同（否则 `INVALID_ARGUMENT`）；离开 dedicated 时确认被清除。
            status (Union[Unset, UpdateModelGatewayProviderRequestStatus]):
            allowed_project_ids (Union[Unset, list[str]]):
            model_sync (Union[Unset, UpdateModelGatewayProviderRequestModelSync]): 是否定期同步上游模型列表
            auto_disable_missing (Union[Unset, bool]): 同步时自动停用上游已没有的模型对应的目录条目
            disable_on_empty_list (Union[Unset, bool]): 上游列表为空时也自动停用（需要 `auto_disable_missing` 为 true，否则
                `INVALID_ARGUMENT`；关闭自动停用时一并关闭）
            notify_email (Union[Unset, bool]): 自动停用时另发邮件给租户管理员（需要 `auto_disable_missing` 为 true 且部署配置了邮件，否则
                `INVALID_ARGUMENT`；关闭自动停用时一并关闭）
            effort_rounding (Union[Unset, UpdateModelGatewayProviderRequestEffortRounding]): 推理强度的取舍方向覆盖（D-084 第 155 项），见
                `ModelGatewayProvider.effort_rounding`；省略时新建为 `inherit`、修改时不变
            reconcile_quota_per_unit (Union[Unset, bool]): 对账时按 QuotaPerUnit 比较费用（第 179 项），见
                `ModelGatewayProvider.reconcile_quota_per_unit`；只用于 New API（其他插件只能为 `false`，否则 `INVALID_ARGUMENT`）。省略时新建为
                `false`、修改时不变
            reconcile_scope (Union[Unset, UpdateModelGatewayProviderRequestReconcileScope]): 对账读取的后端记录范围（第 180 项），见
                `ModelGatewayProvider.reconcile_scope`；只用于 New API（其他插件只能为 `backend_user`）。省略时新建为 `backend_user`、修改时不变
            rotation_delete_original_key (Union[Unset, bool]): 第一次托管轮换后删除原有的推理 Key（第 182 项），见
                `ModelGatewayProvider.rotation_delete_original_key`；只用于外部连接（自有供应商只能为 `true`）。省略时新建为 `true`、修改时不变
            single_upstream_account (Union[Unset, bool]): 确认这个连接的模型在后端只有一个上游账户，登记 Responses 的 continuation 绑定（第 195 项），见
                `ModelGatewayProvider.single_upstream_account`；省略时新建为 false、修改时不变。只能对 New API 与 Sub2API 的外部连接开启
                （否则 `INVALID_ARGUMENT`，`details.field=single_upstream_account`）。写入审计参数。
     """

    conversion: Union[Unset, UpdateModelGatewayProviderRequestConversion] = UNSET
    name: Union[Unset, str] = UNSET
    upstream_base_url: Union[Unset, str] = UNSET
    base_api: Union[Unset, UpdateModelGatewayProviderRequestBaseApi] = UNSET
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    auth_header: Union[Unset, UpdateModelGatewayProviderRequestAuthHeader] = UNSET
    fetch_models: Union[Unset, bool] = UNSET
    backend_version: Union[Unset, str] = UNSET
    inference_base_url: Union[Unset, str] = UNSET
    inference_api_key: Union[Unset, str] = UNSET
    management_base_url: Union[Unset, str] = UNSET
    management_api_key: Union[Unset, str] = UNSET
    external_scope_ref: Union[Unset, str] = UNSET
    management_scope: Union[Unset, UpdateModelGatewayProviderRequestManagementScope] = UNSET
    dedicated_attestation: Union[Unset, str] = UNSET
    status: Union[Unset, UpdateModelGatewayProviderRequestStatus] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    model_sync: Union[Unset, UpdateModelGatewayProviderRequestModelSync] = UNSET
    auto_disable_missing: Union[Unset, bool] = UNSET
    disable_on_empty_list: Union[Unset, bool] = UNSET
    notify_email: Union[Unset, bool] = UNSET
    effort_rounding: Union[Unset, UpdateModelGatewayProviderRequestEffortRounding] = UNSET
    reconcile_quota_per_unit: Union[Unset, bool] = UNSET
    reconcile_scope: Union[Unset, UpdateModelGatewayProviderRequestReconcileScope] = UNSET
    rotation_delete_original_key: Union[Unset, bool] = UNSET
    single_upstream_account: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        conversion: Union[Unset, str] = UNSET
        if not isinstance(self.conversion, Unset):
            conversion = self.conversion.value


        name = self.name

        upstream_base_url = self.upstream_base_url

        base_api: Union[Unset, str] = UNSET
        if not isinstance(self.base_api, Unset):
            base_api = self.base_api.value


        chat_base_url = self.chat_base_url

        responses_base_url = self.responses_base_url

        anthropic_base_url = self.anthropic_base_url

        models_url = self.models_url

        auth_header: Union[Unset, str] = UNSET
        if not isinstance(self.auth_header, Unset):
            auth_header = self.auth_header.value


        fetch_models = self.fetch_models

        backend_version = self.backend_version

        inference_base_url = self.inference_base_url

        inference_api_key = self.inference_api_key

        management_base_url = self.management_base_url

        management_api_key = self.management_api_key

        external_scope_ref = self.external_scope_ref

        management_scope: Union[Unset, str] = UNSET
        if not isinstance(self.management_scope, Unset):
            management_scope = self.management_scope.value


        dedicated_attestation = self.dedicated_attestation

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


        reconcile_quota_per_unit = self.reconcile_quota_per_unit

        reconcile_scope: Union[Unset, str] = UNSET
        if not isinstance(self.reconcile_scope, Unset):
            reconcile_scope = self.reconcile_scope.value


        rotation_delete_original_key = self.rotation_delete_original_key

        single_upstream_account = self.single_upstream_account


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if conversion is not UNSET:
            field_dict["conversion"] = conversion
        if name is not UNSET:
            field_dict["name"] = name
        if upstream_base_url is not UNSET:
            field_dict["upstream_base_url"] = upstream_base_url
        if base_api is not UNSET:
            field_dict["base_api"] = base_api
        if chat_base_url is not UNSET:
            field_dict["chat_base_url"] = chat_base_url
        if responses_base_url is not UNSET:
            field_dict["responses_base_url"] = responses_base_url
        if anthropic_base_url is not UNSET:
            field_dict["anthropic_base_url"] = anthropic_base_url
        if models_url is not UNSET:
            field_dict["models_url"] = models_url
        if auth_header is not UNSET:
            field_dict["auth_header"] = auth_header
        if fetch_models is not UNSET:
            field_dict["fetch_models"] = fetch_models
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
        if management_scope is not UNSET:
            field_dict["management_scope"] = management_scope
        if dedicated_attestation is not UNSET:
            field_dict["dedicated_attestation"] = dedicated_attestation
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
        if reconcile_quota_per_unit is not UNSET:
            field_dict["reconcile_quota_per_unit"] = reconcile_quota_per_unit
        if reconcile_scope is not UNSET:
            field_dict["reconcile_scope"] = reconcile_scope
        if rotation_delete_original_key is not UNSET:
            field_dict["rotation_delete_original_key"] = rotation_delete_original_key
        if single_upstream_account is not UNSET:
            field_dict["single_upstream_account"] = single_upstream_account

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _conversion = d.pop("conversion", UNSET)
        conversion: Union[Unset, UpdateModelGatewayProviderRequestConversion]
        if isinstance(_conversion,  Unset):
            conversion = UNSET
        else:
            conversion = UpdateModelGatewayProviderRequestConversion(_conversion)




        name = d.pop("name", UNSET)

        upstream_base_url = d.pop("upstream_base_url", UNSET)

        _base_api = d.pop("base_api", UNSET)
        base_api: Union[Unset, UpdateModelGatewayProviderRequestBaseApi]
        if isinstance(_base_api,  Unset):
            base_api = UNSET
        else:
            base_api = UpdateModelGatewayProviderRequestBaseApi(_base_api)




        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, UpdateModelGatewayProviderRequestAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = UpdateModelGatewayProviderRequestAuthHeader(_auth_header)




        fetch_models = d.pop("fetch_models", UNSET)

        backend_version = d.pop("backend_version", UNSET)

        inference_base_url = d.pop("inference_base_url", UNSET)

        inference_api_key = d.pop("inference_api_key", UNSET)

        management_base_url = d.pop("management_base_url", UNSET)

        management_api_key = d.pop("management_api_key", UNSET)

        external_scope_ref = d.pop("external_scope_ref", UNSET)

        _management_scope = d.pop("management_scope", UNSET)
        management_scope: Union[Unset, UpdateModelGatewayProviderRequestManagementScope]
        if isinstance(_management_scope,  Unset):
            management_scope = UNSET
        else:
            management_scope = UpdateModelGatewayProviderRequestManagementScope(_management_scope)




        dedicated_attestation = d.pop("dedicated_attestation", UNSET)

        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateModelGatewayProviderRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateModelGatewayProviderRequestStatus(_status)




        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        _model_sync = d.pop("model_sync", UNSET)
        model_sync: Union[Unset, UpdateModelGatewayProviderRequestModelSync]
        if isinstance(_model_sync,  Unset):
            model_sync = UNSET
        else:
            model_sync = UpdateModelGatewayProviderRequestModelSync(_model_sync)




        auto_disable_missing = d.pop("auto_disable_missing", UNSET)

        disable_on_empty_list = d.pop("disable_on_empty_list", UNSET)

        notify_email = d.pop("notify_email", UNSET)

        _effort_rounding = d.pop("effort_rounding", UNSET)
        effort_rounding: Union[Unset, UpdateModelGatewayProviderRequestEffortRounding]
        if isinstance(_effort_rounding,  Unset):
            effort_rounding = UNSET
        else:
            effort_rounding = UpdateModelGatewayProviderRequestEffortRounding(_effort_rounding)




        reconcile_quota_per_unit = d.pop("reconcile_quota_per_unit", UNSET)

        _reconcile_scope = d.pop("reconcile_scope", UNSET)
        reconcile_scope: Union[Unset, UpdateModelGatewayProviderRequestReconcileScope]
        if isinstance(_reconcile_scope,  Unset):
            reconcile_scope = UNSET
        else:
            reconcile_scope = UpdateModelGatewayProviderRequestReconcileScope(_reconcile_scope)




        rotation_delete_original_key = d.pop("rotation_delete_original_key", UNSET)

        single_upstream_account = d.pop("single_upstream_account", UNSET)

        update_model_gateway_provider_request = cls(
            conversion=conversion,
            name=name,
            upstream_base_url=upstream_base_url,
            base_api=base_api,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            auth_header=auth_header,
            fetch_models=fetch_models,
            backend_version=backend_version,
            inference_base_url=inference_base_url,
            inference_api_key=inference_api_key,
            management_base_url=management_base_url,
            management_api_key=management_api_key,
            external_scope_ref=external_scope_ref,
            management_scope=management_scope,
            dedicated_attestation=dedicated_attestation,
            status=status,
            allowed_project_ids=allowed_project_ids,
            model_sync=model_sync,
            auto_disable_missing=auto_disable_missing,
            disable_on_empty_list=disable_on_empty_list,
            notify_email=notify_email,
            effort_rounding=effort_rounding,
            reconcile_quota_per_unit=reconcile_quota_per_unit,
            reconcile_scope=reconcile_scope,
            rotation_delete_original_key=rotation_delete_original_key,
            single_upstream_account=single_upstream_account,
        )


        update_model_gateway_provider_request.additional_properties = d
        return update_model_gateway_provider_request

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
