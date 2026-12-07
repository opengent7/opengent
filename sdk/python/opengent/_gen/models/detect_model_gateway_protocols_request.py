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

from ..models.detect_model_gateway_protocols_request_auth_header import (
    DetectModelGatewayProtocolsRequestAuthHeader,
)
from ..models.detect_model_gateway_protocols_request_base_api import (
    DetectModelGatewayProtocolsRequestBaseApi,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="DetectModelGatewayProtocolsRequest")



@_attrs_define
class DetectModelGatewayProtocolsRequest:
    """ 探测上游支持的协议（可选对已选模型逐个探测，D-124）；可提供已保存的 `provider_id` 或保存前的瞬态地址与 `api_key`。

        Attributes:
            provider_id (Union[Unset, str]): 可选：已保存的自有供应商 ID；省略 `api_key` 或对应地址时复用已保存配置
            base_url (Union[Unset, str]): 编辑器当前输入的主 Base URL；将按协议自动推导各协议探测地址
            base_api (Union[Unset, DetectModelGatewayProtocolsRequestBaseApi]):
            chat_base_url (Union[Unset, str]):
            responses_base_url (Union[Unset, str]):
            anthropic_base_url (Union[Unset, str]):
            models_url (Union[Unset, str]):
            api_key (Union[Unset, str]): 可选：瞬态 API Key（仅用于本次探测，不落盘不记录，返回前清零）
            auth_header (Union[Unset, DetectModelGatewayProtocolsRequestAuthHeader]):
            model (Union[Unset, str]): 可选：用于探测的模型 ID；留空时优先从 `models` 或上游模型列表中挑选
            models (Union[Unset, list[str]]): 可选：逐个探测的已选模型 ID 列表（最多 12 个）
            per_model (Union[Unset, bool]): 为 true 时按 `models` 逐模型输出各协议的兼容性矩阵
            fetch_models (Union[Unset, bool]): 可选：默认 true；为 false 时禁止在保存前探测中自动调用上游 `/models`（适用于套餐 `/models` 返回 404
                或非套餐模型的预设，D-125）
     """

    provider_id: Union[Unset, str] = UNSET
    base_url: Union[Unset, str] = UNSET
    base_api: Union[Unset, DetectModelGatewayProtocolsRequestBaseApi] = UNSET
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    api_key: Union[Unset, str] = UNSET
    auth_header: Union[Unset, DetectModelGatewayProtocolsRequestAuthHeader] = UNSET
    model: Union[Unset, str] = UNSET
    models: Union[Unset, list[str]] = UNSET
    per_model: Union[Unset, bool] = UNSET
    fetch_models: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        base_url = self.base_url

        base_api: Union[Unset, str] = UNSET
        if not isinstance(self.base_api, Unset):
            base_api = self.base_api.value


        chat_base_url = self.chat_base_url

        responses_base_url = self.responses_base_url

        anthropic_base_url = self.anthropic_base_url

        models_url = self.models_url

        api_key = self.api_key

        auth_header: Union[Unset, str] = UNSET
        if not isinstance(self.auth_header, Unset):
            auth_header = self.auth_header.value


        model = self.model

        models: Union[Unset, list[str]] = UNSET
        if not isinstance(self.models, Unset):
            models = self.models



        per_model = self.per_model

        fetch_models = self.fetch_models


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if provider_id is not UNSET:
            field_dict["provider_id"] = provider_id
        if base_url is not UNSET:
            field_dict["base_url"] = base_url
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
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if auth_header is not UNSET:
            field_dict["auth_header"] = auth_header
        if model is not UNSET:
            field_dict["model"] = model
        if models is not UNSET:
            field_dict["models"] = models
        if per_model is not UNSET:
            field_dict["per_model"] = per_model
        if fetch_models is not UNSET:
            field_dict["fetch_models"] = fetch_models

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id", UNSET)

        base_url = d.pop("base_url", UNSET)

        _base_api = d.pop("base_api", UNSET)
        base_api: Union[Unset, DetectModelGatewayProtocolsRequestBaseApi]
        if isinstance(_base_api,  Unset):
            base_api = UNSET
        else:
            base_api = DetectModelGatewayProtocolsRequestBaseApi(_base_api)




        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        api_key = d.pop("api_key", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, DetectModelGatewayProtocolsRequestAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = DetectModelGatewayProtocolsRequestAuthHeader(_auth_header)




        model = d.pop("model", UNSET)

        models = cast(list[str], d.pop("models", UNSET))


        per_model = d.pop("per_model", UNSET)

        fetch_models = d.pop("fetch_models", UNSET)

        detect_model_gateway_protocols_request = cls(
            provider_id=provider_id,
            base_url=base_url,
            base_api=base_api,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            api_key=api_key,
            auth_header=auth_header,
            model=model,
            models=models,
            per_model=per_model,
            fetch_models=fetch_models,
        )


        detect_model_gateway_protocols_request.additional_properties = d
        return detect_model_gateway_protocols_request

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
