from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_capabilities_egress import SandboxCapabilitiesEgress
from ..models.sandbox_capabilities_hibernate import SandboxCapabilitiesHibernate
from ..models.sandbox_capabilities_persistence import SandboxCapabilitiesPersistence
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxCapabilities")



@_attrs_define
class SandboxCapabilities:
    """ 沙箱目标（或驱动）的能力声明（M7-1，`arch-provider.md`"能力声明"）：驱动默认值按目标配置覆盖托管方式。
    `hibernate=stop` 的目标休眠即停止：唤醒为冷启动，正在运行的进程会重启（界面须标注）。

        Attributes:
            persistence (SandboxCapabilitiesPersistence): 停止后数据保存在哪里：持久卷、平台暂停、平台快照
            hibernate (SandboxCapabilitiesHibernate): 休眠是平台暂停（保留进程与内存）还是停止（唤醒为冷启动）
            egress (SandboxCapabilitiesEgress): 出站方式（沙箱目标为目标的 `egress_mode`：`tunnel` 经实例主动隧道交给 Gateway，`platform`
                由沙箱平台的原生策略执行；驱动的默认能力为 `tunnel`）
            hosting (str): `self-hosted` / `saas`；驱动没有默认托管方式时为空
            user_isolation (bool): 能否以 root 启动 og-init 并切换到 og-runtime / agent；为 false 时不能注入租户 / 项目级密钥
            custom_image (bool): 能否运行租户的自定义镜像（以平台签发的凭据拉取平台仓库中的镜像）。沙箱驱动（M7-8）：`vercel`（控制面拉取后推送到租户的 Vercel Container
                Registry）、`daytona`（平台仓库登记为组织的镜像仓库）、`e2b`（模板构建请求带仓库凭据，CubeSandbox 同）、`opensandbox`（创建请求的 `image.auth`）为
                true；使用自定义镜像的实例只调度到为 true 且架构相同（linux/amd64）的目标
            max_run_seconds (int): 平台的单次运行上限（秒），0 表示不限。`e2b` 按目标计算：`options.session_cap`，省略时 `saas` 为部署配置
                `sandbox.e2b_session_cap`（默认 24 小时）、`self-hosted` 为 0；驱动列表中的默认能力按自托管计算（0）。`vercel` 为 24 小时
     """

    persistence: SandboxCapabilitiesPersistence
    hibernate: SandboxCapabilitiesHibernate
    egress: SandboxCapabilitiesEgress
    hosting: str
    user_isolation: bool
    custom_image: bool
    max_run_seconds: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        persistence = self.persistence.value

        hibernate = self.hibernate.value

        egress = self.egress.value

        hosting = self.hosting

        user_isolation = self.user_isolation

        custom_image = self.custom_image

        max_run_seconds = self.max_run_seconds


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "persistence": persistence,
            "hibernate": hibernate,
            "egress": egress,
            "hosting": hosting,
            "user_isolation": user_isolation,
            "custom_image": custom_image,
            "max_run_seconds": max_run_seconds,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        persistence = SandboxCapabilitiesPersistence(d.pop("persistence"))




        hibernate = SandboxCapabilitiesHibernate(d.pop("hibernate"))




        egress = SandboxCapabilitiesEgress(d.pop("egress"))




        hosting = d.pop("hosting")

        user_isolation = d.pop("user_isolation")

        custom_image = d.pop("custom_image")

        max_run_seconds = d.pop("max_run_seconds")

        sandbox_capabilities = cls(
            persistence=persistence,
            hibernate=hibernate,
            egress=egress,
            hosting=hosting,
            user_isolation=user_isolation,
            custom_image=custom_image,
            max_run_seconds=max_run_seconds,
        )


        sandbox_capabilities.additional_properties = d
        return sandbox_capabilities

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
