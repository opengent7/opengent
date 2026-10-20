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

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentACPSpec")



@_attrs_define
class AgentACPSpec:
    """ ACP 条目的启动与认证约定（只读，由平台预置）。只在 `kind=acp` 时出现。

        Attributes:
            registry_id (str): ACP 注册表中的 id Example: qwen-code.
            args (list[str]): ACP 启动参数 Example: ['--acp'].
            auth_method_id (str): 唯一允许的 ACP 认证方式（API Key 方式，禁止个人登录） Example: openai.
            model_provider_type (str): 所需的模型供应商类型；租户没有该类型的供应商时实例中不出现这个 Agent Example: openai.
            wrapper (str): Runtime 镜像中的包装脚本名（/opt/opengent/bin 下） Example: qwen.
            npm_package (Union[Unset, str]): npm 分发的包名；版本制品的 npm 规格必须是这个包 Example: @qwen-code/qwen-code.
     """

    registry_id: str
    args: list[str]
    auth_method_id: str
    model_provider_type: str
    wrapper: str
    npm_package: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        registry_id = self.registry_id

        args = self.args



        auth_method_id = self.auth_method_id

        model_provider_type = self.model_provider_type

        wrapper = self.wrapper

        npm_package = self.npm_package


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "registry_id": registry_id,
            "args": args,
            "auth_method_id": auth_method_id,
            "model_provider_type": model_provider_type,
            "wrapper": wrapper,
        })
        if npm_package is not UNSET:
            field_dict["npm_package"] = npm_package

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        registry_id = d.pop("registry_id")

        args = cast(list[str], d.pop("args"))


        auth_method_id = d.pop("auth_method_id")

        model_provider_type = d.pop("model_provider_type")

        wrapper = d.pop("wrapper")

        npm_package = d.pop("npm_package", UNSET)

        agent_acp_spec = cls(
            registry_id=registry_id,
            args=args,
            auth_method_id=auth_method_id,
            model_provider_type=model_provider_type,
            wrapper=wrapper,
            npm_package=npm_package,
        )


        agent_acp_spec.additional_properties = d
        return agent_acp_spec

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
