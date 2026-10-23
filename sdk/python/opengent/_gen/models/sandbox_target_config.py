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

from ..models.sandbox_platform_entry import SandboxPlatformEntry
from ..models.sandbox_target_config_driver import SandboxTargetConfigDriver
from ..models.sandbox_target_config_egress_policy import SandboxTargetConfigEgressPolicy
from ..models.sandbox_target_config_hosting import SandboxTargetConfigHosting
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_check import SandboxCheck
  from ..models.sandbox_template import SandboxTemplate





T = TypeVar("T", bound="SandboxTargetConfig")



@_attrs_define
class SandboxTargetConfig:
    """ 
        Attributes:
            driver (SandboxTargetConfigDriver):
            hosting (SandboxTargetConfigHosting):
            endpoint (str):
            region (str):
            data_processor (str):
            max_concurrency (int):
            running_instances (int): 当前占用计算资源的实例数
            key_last4 (str): API Key 末 4 位；空表示尚未填写
            egress_policy (SandboxTargetConfigEgressPolicy): 实例出站的网络层限制由谁执行（见 `SandboxTargetInput.egress_policy`）
            platform_entry (SandboxPlatformEntry): 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）的入口（D-
                080）。`direct`（默认）：平台公布的地址（`tunnel.*_public_addr`）。`relay`：部署配置的公网中继地址（`tunnel.relay_entry`），用于平台不能对公网开放、而沙箱平台（例如
                E2B 云）只允许访问公网地址时；部署未配置中继时返回 `INVALID_STATE`（`details.reason=relay_not_configured`）。只影响之后新建的沙箱，已有实例在重建前沿用原入口
            relay_available (bool): 部署是否配置了公网中继地址（`tunnel.relay_entry`）；为 false 时不能选择 `relay`
            instances_on_other_entry (int): 仍使用另一个入口创建的沙箱的实例数（修改入口后，重建之前沿用原入口）
            check (Union[Unset, SandboxCheck]):
            sandbox_url (Union[Unset, str]): 沙箱流量入口（`e2b`）；空表示按平台约定推导
            templates (Union[Unset, list['SandboxTemplate']]): 目标上由 Runtime 镜像构建的模板（`e2b`；最近更新的在前）。凭据校验通过后预先构建默认 Runtime 版本
                × 默认规格的模板，其余在首次启动时构建
     """

    driver: SandboxTargetConfigDriver
    hosting: SandboxTargetConfigHosting
    endpoint: str
    region: str
    data_processor: str
    max_concurrency: int
    running_instances: int
    key_last4: str
    egress_policy: SandboxTargetConfigEgressPolicy
    platform_entry: SandboxPlatformEntry
    relay_available: bool
    instances_on_other_entry: int
    check: Union[Unset, 'SandboxCheck'] = UNSET
    sandbox_url: Union[Unset, str] = UNSET
    templates: Union[Unset, list['SandboxTemplate']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_check import SandboxCheck
        from ..models.sandbox_template import SandboxTemplate
        driver = self.driver.value

        hosting = self.hosting.value

        endpoint = self.endpoint

        region = self.region

        data_processor = self.data_processor

        max_concurrency = self.max_concurrency

        running_instances = self.running_instances

        key_last4 = self.key_last4

        egress_policy = self.egress_policy.value

        platform_entry = self.platform_entry.value

        relay_available = self.relay_available

        instances_on_other_entry = self.instances_on_other_entry

        check: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.check, Unset):
            check = self.check.to_dict()

        sandbox_url = self.sandbox_url

        templates: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.templates, Unset):
            templates = []
            for templates_item_data in self.templates:
                templates_item = templates_item_data.to_dict()
                templates.append(templates_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "driver": driver,
            "hosting": hosting,
            "endpoint": endpoint,
            "region": region,
            "data_processor": data_processor,
            "max_concurrency": max_concurrency,
            "running_instances": running_instances,
            "key_last4": key_last4,
            "egress_policy": egress_policy,
            "platform_entry": platform_entry,
            "relay_available": relay_available,
            "instances_on_other_entry": instances_on_other_entry,
        })
        if check is not UNSET:
            field_dict["check"] = check
        if sandbox_url is not UNSET:
            field_dict["sandbox_url"] = sandbox_url
        if templates is not UNSET:
            field_dict["templates"] = templates

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_check import SandboxCheck
        from ..models.sandbox_template import SandboxTemplate
        d = dict(src_dict)
        driver = SandboxTargetConfigDriver(d.pop("driver"))




        hosting = SandboxTargetConfigHosting(d.pop("hosting"))




        endpoint = d.pop("endpoint")

        region = d.pop("region")

        data_processor = d.pop("data_processor")

        max_concurrency = d.pop("max_concurrency")

        running_instances = d.pop("running_instances")

        key_last4 = d.pop("key_last4")

        egress_policy = SandboxTargetConfigEgressPolicy(d.pop("egress_policy"))




        platform_entry = SandboxPlatformEntry(d.pop("platform_entry"))




        relay_available = d.pop("relay_available")

        instances_on_other_entry = d.pop("instances_on_other_entry")

        _check = d.pop("check", UNSET)
        check: Union[Unset, SandboxCheck]
        if isinstance(_check,  Unset):
            check = UNSET
        else:
            check = SandboxCheck.from_dict(_check)




        sandbox_url = d.pop("sandbox_url", UNSET)

        templates = []
        _templates = d.pop("templates", UNSET)
        for templates_item_data in (_templates or []):
            templates_item = SandboxTemplate.from_dict(templates_item_data)



            templates.append(templates_item)


        sandbox_target_config = cls(
            driver=driver,
            hosting=hosting,
            endpoint=endpoint,
            region=region,
            data_processor=data_processor,
            max_concurrency=max_concurrency,
            running_instances=running_instances,
            key_last4=key_last4,
            egress_policy=egress_policy,
            platform_entry=platform_entry,
            relay_available=relay_available,
            instances_on_other_entry=instances_on_other_entry,
            check=check,
            sandbox_url=sandbox_url,
            templates=templates,
        )


        sandbox_target_config.additional_properties = d
        return sandbox_target_config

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
