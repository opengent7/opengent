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

from ..models.model_gateway_management_probe_result import (
    ModelGatewayManagementProbeResult,
)
from ..models.model_gateway_management_scope import ModelGatewayManagementScope
from ..models.model_gateway_provider_auth_header import ModelGatewayProviderAuthHeader
from ..models.model_gateway_provider_base_api import ModelGatewayProviderBaseApi
from ..models.model_gateway_provider_conversion import ModelGatewayProviderConversion
from ..models.model_gateway_provider_effort_rounding import (
    ModelGatewayProviderEffortRounding,
)
from ..models.model_gateway_provider_model_sync import ModelGatewayProviderModelSync
from ..models.model_gateway_provider_plugin_key import ModelGatewayProviderPluginKey
from ..models.model_gateway_provider_provider_kind import (
    ModelGatewayProviderProviderKind,
)
from ..models.model_gateway_provider_reconcile_scope import (
    ModelGatewayProviderReconcileScope,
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
            external_scope_ref (str): 外部平台的隔离范围引用（例如专用分组）；管理级别为 `self` 时是管理凭据所属的后端用户（New API 用户 ID 或用户名），级别探测与它比对
            management_scope (ModelGatewayManagementScope): 连接的管理凭据申请的级别：`none` 只有 inference 级别；`self` 后端只授予一个用户的凭据（New API
                普通用户的 PAT），最近一次级别探测
                `ok` 时连接具备 self 级别；`dedicated` 全局管理凭据，最近一次探测 `ok`、平台允许该插件的专属管理、租户已确认且不指向平台自带的后端时
                连接具备 dedicated（含 self）级别
            management_identity (str): 最近一次级别探测读到的后端身份（New API 用户 ID，非秘密）；没有探测或没有读到时为空
            management_result (ModelGatewayManagementProbeResult): 最近一次级别探测的结果：空串为没有申请级别；`pending` 已申请、尚无结果；`ok` 凭据属于
                `external_scope_ref` 指定的后端用户且不是
                管理员；`identity_mismatch` 凭据属于另一个用户；`privileged_credential` 凭据属于管理员 / root（全局凭据，不能作为 self）；
                `unavailable` 控制面无法经 Gateway 探测；dedicated 级别另有 `not_privileged`（凭据不是全局管理凭据）、`shared_backend`（其他租户的
                连接指向同一后端）、`bundled_backend`（平台自带的 Sub2API）；其余为管理读取的失败分类（如 `management_forbidden`）。只有 `ok` 时
                连接具备申请的级别。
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
            base_api (Union[Unset, ModelGatewayProviderBaseApi]): 自有类型编辑器当前主协议页签（D-124）；空表示按 `upstream_provider` 推断
            chat_base_url (Union[Unset, str]): 自有类型的 OpenAI Chat 独立基址（版本化路径，直接拼接 `/chat/completions`，D-124）
            responses_base_url (Union[Unset, str]): 自有类型的 OpenAI Responses 独立基址（版本化路径，直接拼接 `/responses`，D-124）
            anthropic_base_url (Union[Unset, str]): 自有类型的 Anthropic Messages 独立基址（根路径，拼接 `/v1/messages`，D-124）
            models_url (Union[Unset, str]): 可选的自定义模型列表 URL（覆盖默认 `/models` 或 `/v1/models`，D-124）
            auth_header (Union[Unset, ModelGatewayProviderAuthHeader]): 自有类型的认证头选择（D-124）：空串沿用协议默认单头（Anthropic 用 `x-api-
                key`，其余用 `Bearer`）；`both` 仅对非官方 Anthropic 中转同时发送两个头
            fetch_models (Union[Unset, bool]): 是否允许拉取与定期同步上游模型列表（D-124；为 false 时跳过手动/定时模型同步） Default: True.
            management_checked_at (Union[Unset, datetime.datetime]): 最近一次级别探测的时间；没有探测时省略
            dedicated_attested_at (Union[Unset, datetime.datetime]): 租户管理员确认该后端只服务本租户（`dedicated`）的时间；没有确认时省略
            dedicated_attested_by (Union[Unset, str]): 确认人的用户 ID；没有确认时省略
            effort_rounding (Union[Unset, ModelGatewayProviderEffortRounding]): 推理强度的取舍方向（D-084 第 155
                项）：上游模型家族不接受客户端的推理强度、两个最近的取值距离相同时，`up` 取较高的（例如
                `glm-5.3-flash` 上 `medium` → `high`），`down` 取较低的（`medium` → `low`，更省 Token、更快）；`inherit`（默认）取平台设置
                `effort_rounding`（默认 `up`）。只影响 OpenGent 做的协议转换，下一个请求即生效。
            reconcile_quota_per_unit (Union[Unset, bool]): 对账时比较费用（第 179 项，只用于 New API，默认 `false`）：按后端报告的
                QuotaPerUnit（每美元的额度点数，`GET /api/status`）把额度点数
                换算为美元，与 OpenGent 的目录估算按 1% 规则比较；后端没有报告可用的 QuotaPerUnit 时报告注明 `quota_per_unit_unavailable` 并跳过费用比较。
                换算后的金额包含后端的分组倍率等，与目录估算口径可能不同。总是返回。
            reconcile_scope (Union[Unset, ModelGatewayProviderReconcileScope]): 对账读取的后端记录范围（第 180 项，只用于 New
                API）：`backend_user`（默认）读整个后端用户（`self`）或全部用户（`dedicated`）的消费日志，
                同一用户其他令牌的请求显示为 OpenGent 缺失；`current_token` 只读连接当前推理令牌（按令牌名称）的记录，托管轮换前旧令牌的请求显示为
                后端缺失（报告注明 `rotated_tokens_missing`）。总是返回。
            rotation_delete_original_key (Union[Unset, bool]): 第一次托管轮换后删除管理员原有的推理 Key（第 182 项，默认 `true`）。`false` 时原 Key
                留在后端照常可用（操作带警告
                `original_key_kept`），之后的轮换与删除连接都只删除 OpenGent 新建的 Key。总是返回。
            single_upstream_account (Union[Unset, bool]): 租户管理员确认“这个连接的模型在后端只有一个上游账户”（第 195 项，默认 false；只用于 New API 与 Sub2API
                的外部连接）。
                外部后端在自己的渠道 / 账户之间调度，默认不登记 Responses 的 continuation 绑定（继续得到 `CONTINUATION_EXPIRED`）。开启后
                同协议直通、`store` 不为 false 的 Responses 回复与自有连接一样登记绑定（只存响应 ID 的哈希、按调用方隔离、有效期
                `model_gateway.continuation_ttl`、模型名与撤销校验相同），continuation 只发往这个连接一次。后端实际上有多个上游账户时，
                continuation 可能到达没有保存该回复的账户，成员会看到上游的“previous response not found”一类错误。关闭后不再登记，已登记的
                绑定继续时 `CONTINUATION_UNSUPPORTED`（不调用后端；重新开启后在有效期内恢复）。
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
    management_scope: ModelGatewayManagementScope
    management_identity: str
    management_result: ModelGatewayManagementProbeResult
    status: ModelGatewayProviderStatus
    allowed_project_ids: list[str]
    created_at: datetime.datetime
    updated_at: datetime.datetime
    conversion: ModelGatewayProviderConversion = ModelGatewayProviderConversion.OPENGENT
    model_sync: ModelGatewayProviderModelSync = ModelGatewayProviderModelSync.OFF
    auto_disable_missing: bool = False
    disable_on_empty_list: bool = False
    notify_email: bool = False
    base_api: Union[Unset, ModelGatewayProviderBaseApi] = UNSET
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    auth_header: Union[Unset, ModelGatewayProviderAuthHeader] = UNSET
    fetch_models: Union[Unset, bool] = True
    management_checked_at: Union[Unset, datetime.datetime] = UNSET
    dedicated_attested_at: Union[Unset, datetime.datetime] = UNSET
    dedicated_attested_by: Union[Unset, str] = UNSET
    effort_rounding: Union[Unset, ModelGatewayProviderEffortRounding] = UNSET
    reconcile_quota_per_unit: Union[Unset, bool] = UNSET
    reconcile_scope: Union[Unset, ModelGatewayProviderReconcileScope] = UNSET
    rotation_delete_original_key: Union[Unset, bool] = UNSET
    single_upstream_account: Union[Unset, bool] = UNSET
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

        management_scope = self.management_scope.value

        management_identity = self.management_identity

        management_result = self.management_result.value

        status = self.status.value

        allowed_project_ids = self.allowed_project_ids



        model_sync = self.model_sync.value

        auto_disable_missing = self.auto_disable_missing

        disable_on_empty_list = self.disable_on_empty_list

        notify_email = self.notify_email

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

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

        management_checked_at: Union[Unset, str] = UNSET
        if not isinstance(self.management_checked_at, Unset):
            management_checked_at = self.management_checked_at.isoformat()

        dedicated_attested_at: Union[Unset, str] = UNSET
        if not isinstance(self.dedicated_attested_at, Unset):
            dedicated_attested_at = self.dedicated_attested_at.isoformat()

        dedicated_attested_by = self.dedicated_attested_by

        effort_rounding: Union[Unset, str] = UNSET
        if not isinstance(self.effort_rounding, Unset):
            effort_rounding = self.effort_rounding.value


        reconcile_quota_per_unit = self.reconcile_quota_per_unit

        reconcile_scope: Union[Unset, str] = UNSET
        if not isinstance(self.reconcile_scope, Unset):
            reconcile_scope = self.reconcile_scope.value


        rotation_delete_original_key = self.rotation_delete_original_key

        single_upstream_account = self.single_upstream_account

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
            "management_scope": management_scope,
            "management_identity": management_identity,
            "management_result": management_result,
            "status": status,
            "allowed_project_ids": allowed_project_ids,
            "model_sync": model_sync,
            "auto_disable_missing": auto_disable_missing,
            "disable_on_empty_list": disable_on_empty_list,
            "notify_email": notify_email,
            "created_at": created_at,
            "updated_at": updated_at,
        })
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
        if management_checked_at is not UNSET:
            field_dict["management_checked_at"] = management_checked_at
        if dedicated_attested_at is not UNSET:
            field_dict["dedicated_attested_at"] = dedicated_attested_at
        if dedicated_attested_by is not UNSET:
            field_dict["dedicated_attested_by"] = dedicated_attested_by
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

        management_scope = ModelGatewayManagementScope(d.pop("management_scope"))




        management_identity = d.pop("management_identity")

        management_result = ModelGatewayManagementProbeResult(d.pop("management_result"))




        status = ModelGatewayProviderStatus(d.pop("status"))




        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        model_sync = ModelGatewayProviderModelSync(d.pop("model_sync"))




        auto_disable_missing = d.pop("auto_disable_missing")

        disable_on_empty_list = d.pop("disable_on_empty_list")

        notify_email = d.pop("notify_email")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _base_api = d.pop("base_api", UNSET)
        base_api: Union[Unset, ModelGatewayProviderBaseApi]
        if isinstance(_base_api,  Unset):
            base_api = UNSET
        else:
            base_api = ModelGatewayProviderBaseApi(_base_api)




        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, ModelGatewayProviderAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = ModelGatewayProviderAuthHeader(_auth_header)




        fetch_models = d.pop("fetch_models", UNSET)

        _management_checked_at = d.pop("management_checked_at", UNSET)
        management_checked_at: Union[Unset, datetime.datetime]
        if isinstance(_management_checked_at,  Unset):
            management_checked_at = UNSET
        else:
            management_checked_at = isoparse(_management_checked_at)




        _dedicated_attested_at = d.pop("dedicated_attested_at", UNSET)
        dedicated_attested_at: Union[Unset, datetime.datetime]
        if isinstance(_dedicated_attested_at,  Unset):
            dedicated_attested_at = UNSET
        else:
            dedicated_attested_at = isoparse(_dedicated_attested_at)




        dedicated_attested_by = d.pop("dedicated_attested_by", UNSET)

        _effort_rounding = d.pop("effort_rounding", UNSET)
        effort_rounding: Union[Unset, ModelGatewayProviderEffortRounding]
        if isinstance(_effort_rounding,  Unset):
            effort_rounding = UNSET
        else:
            effort_rounding = ModelGatewayProviderEffortRounding(_effort_rounding)




        reconcile_quota_per_unit = d.pop("reconcile_quota_per_unit", UNSET)

        _reconcile_scope = d.pop("reconcile_scope", UNSET)
        reconcile_scope: Union[Unset, ModelGatewayProviderReconcileScope]
        if isinstance(_reconcile_scope,  Unset):
            reconcile_scope = UNSET
        else:
            reconcile_scope = ModelGatewayProviderReconcileScope(_reconcile_scope)




        rotation_delete_original_key = d.pop("rotation_delete_original_key", UNSET)

        single_upstream_account = d.pop("single_upstream_account", UNSET)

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
            management_scope=management_scope,
            management_identity=management_identity,
            management_result=management_result,
            status=status,
            allowed_project_ids=allowed_project_ids,
            model_sync=model_sync,
            auto_disable_missing=auto_disable_missing,
            disable_on_empty_list=disable_on_empty_list,
            notify_email=notify_email,
            created_at=created_at,
            updated_at=updated_at,
            base_api=base_api,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            auth_header=auth_header,
            fetch_models=fetch_models,
            management_checked_at=management_checked_at,
            dedicated_attested_at=dedicated_attested_at,
            dedicated_attested_by=dedicated_attested_by,
            effort_rounding=effort_rounding,
            reconcile_quota_per_unit=reconcile_quota_per_unit,
            reconcile_scope=reconcile_scope,
            rotation_delete_original_key=rotation_delete_original_key,
            single_upstream_account=single_upstream_account,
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
