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

from ..models.update_sandbox_target_request_driver import (
  UpdateSandboxTargetRequestDriver,
)
from ..models.update_sandbox_target_request_egress_policy import (
  UpdateSandboxTargetRequestEgressPolicy,
)
from ..models.update_sandbox_target_request_hosting import (
  UpdateSandboxTargetRequestHosting,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_target_options import SandboxTargetOptions





T = TypeVar("T", bound="UpdateSandboxTargetRequest")



@_attrs_define
class UpdateSandboxTargetRequest:
    """ 沙箱目标配置的部分修改（只用于 `type=sandbox` 的目标，省略的项保持不变）。
    修改 `driver`、`hosting` 或寻址选项（`options.team_id`、`options.project_id`、`options.region`）要求目标上没有未清除的实例，
    否则返回 `INVALID_STATE`（`details.reason=target_has_instances`）。切换托管方式为 `saas` 需要套餐开放 `allow_saas_sandbox`
    并设置 `acknowledge_data_processing=true`。修改 `driver`、`hosting`、`endpoint`、`sandbox_url` 或 `options` 且已保存 API Key 时，
    服务端会用已保存的 Key 重新校验并更新目标健康状态。

        Attributes:
            driver (Union[Unset, UpdateSandboxTargetRequestDriver]): 驱动（目标无未清除实例时可改；须为平台已注册且当前提供的驱动）
            hosting (Union[Unset, UpdateSandboxTargetRequestHosting]): 托管方式（目标无未清除实例时可改；切换为 `saas` 需套餐开放并确认数据处理）
            endpoint (Union[Unset, str]): 平台 API 地址（http(s) URL）
            sandbox_url (Union[Unset, str]): 只用于 `e2b`：沙箱流量入口；传空字符串表示清空并按平台约定推导
            egress_policy (Union[Unset, UpdateSandboxTargetRequestEgressPolicy]): 实例出站的网络层限制由谁执行（`cluster` 只用于自托管的
                `opensandbox`）
            region (Union[Unset, str]): 数据驻留地域（`saas` 必填）
            data_processor (Union[Unset, str]): 数据处理方（`saas` 必填）
            max_concurrency (Union[Unset, int]): 平台账号的并发限额
            acknowledge_data_processing (Union[Unset, bool]): 切换托管方式为 `saas` 时必须为 true
            options (Union[Unset, SandboxTargetOptions]): 按驱动校验的非机密选项（M7-1），创建后不能修改；凭据不得放在这里（只经 `setTargetSandboxCredential`
                写入）。值为 1–100 个字母、数字、`_`、`.` 或 `-`。
                - `opensandbox`：没有选项（省略或空对象）。
                - `e2b`：`session_cap` 可选（单次运行上限，见该字段）。
                - `vercel`：`team_id`、`project_id` 必填（Access Token 覆盖整个 team，沙箱按 team + project 寻址）；`region` 可选（Vercel 区域，例如
                `iad1`、`fra1`；为空时使用项目的默认区域，再其次 `iad1`；快照只在所在区域，创建后不能修改）。
                - `daytona`：`region` 可选（为空时使用组织默认区域）。
                其他键返回 `INVALID_ARGUMENT`（`details.field=sandbox.options`）。
                 Example: {'team_id': 'team_abc123', 'project_id': 'prj_def456'}.
     """

    driver: Union[Unset, UpdateSandboxTargetRequestDriver] = UNSET
    hosting: Union[Unset, UpdateSandboxTargetRequestHosting] = UNSET
    endpoint: Union[Unset, str] = UNSET
    sandbox_url: Union[Unset, str] = UNSET
    egress_policy: Union[Unset, UpdateSandboxTargetRequestEgressPolicy] = UNSET
    region: Union[Unset, str] = UNSET
    data_processor: Union[Unset, str] = UNSET
    max_concurrency: Union[Unset, int] = UNSET
    acknowledge_data_processing: Union[Unset, bool] = UNSET
    options: Union[Unset, 'SandboxTargetOptions'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_target_options import SandboxTargetOptions
        driver: Union[Unset, str] = UNSET
        if not isinstance(self.driver, Unset):
            driver = self.driver.value


        hosting: Union[Unset, str] = UNSET
        if not isinstance(self.hosting, Unset):
            hosting = self.hosting.value


        endpoint = self.endpoint

        sandbox_url = self.sandbox_url

        egress_policy: Union[Unset, str] = UNSET
        if not isinstance(self.egress_policy, Unset):
            egress_policy = self.egress_policy.value


        region = self.region

        data_processor = self.data_processor

        max_concurrency = self.max_concurrency

        acknowledge_data_processing = self.acknowledge_data_processing

        options: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.options, Unset):
            options = self.options.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if driver is not UNSET:
            field_dict["driver"] = driver
        if hosting is not UNSET:
            field_dict["hosting"] = hosting
        if endpoint is not UNSET:
            field_dict["endpoint"] = endpoint
        if sandbox_url is not UNSET:
            field_dict["sandbox_url"] = sandbox_url
        if egress_policy is not UNSET:
            field_dict["egress_policy"] = egress_policy
        if region is not UNSET:
            field_dict["region"] = region
        if data_processor is not UNSET:
            field_dict["data_processor"] = data_processor
        if max_concurrency is not UNSET:
            field_dict["max_concurrency"] = max_concurrency
        if acknowledge_data_processing is not UNSET:
            field_dict["acknowledge_data_processing"] = acknowledge_data_processing
        if options is not UNSET:
            field_dict["options"] = options

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_target_options import SandboxTargetOptions
        d = dict(src_dict)
        _driver = d.pop("driver", UNSET)
        driver: Union[Unset, UpdateSandboxTargetRequestDriver]
        if isinstance(_driver,  Unset):
            driver = UNSET
        else:
            driver = UpdateSandboxTargetRequestDriver(_driver)




        _hosting = d.pop("hosting", UNSET)
        hosting: Union[Unset, UpdateSandboxTargetRequestHosting]
        if isinstance(_hosting,  Unset):
            hosting = UNSET
        else:
            hosting = UpdateSandboxTargetRequestHosting(_hosting)




        endpoint = d.pop("endpoint", UNSET)

        sandbox_url = d.pop("sandbox_url", UNSET)

        _egress_policy = d.pop("egress_policy", UNSET)
        egress_policy: Union[Unset, UpdateSandboxTargetRequestEgressPolicy]
        if isinstance(_egress_policy,  Unset):
            egress_policy = UNSET
        else:
            egress_policy = UpdateSandboxTargetRequestEgressPolicy(_egress_policy)




        region = d.pop("region", UNSET)

        data_processor = d.pop("data_processor", UNSET)

        max_concurrency = d.pop("max_concurrency", UNSET)

        acknowledge_data_processing = d.pop("acknowledge_data_processing", UNSET)

        _options = d.pop("options", UNSET)
        options: Union[Unset, SandboxTargetOptions]
        if isinstance(_options,  Unset):
            options = UNSET
        else:
            options = SandboxTargetOptions.from_dict(_options)




        update_sandbox_target_request = cls(
            driver=driver,
            hosting=hosting,
            endpoint=endpoint,
            sandbox_url=sandbox_url,
            egress_policy=egress_policy,
            region=region,
            data_processor=data_processor,
            max_concurrency=max_concurrency,
            acknowledge_data_processing=acknowledge_data_processing,
            options=options,
        )


        update_sandbox_target_request.additional_properties = d
        return update_sandbox_target_request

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
