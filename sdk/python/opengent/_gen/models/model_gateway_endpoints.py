from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayEndpoints")



@_attrs_define
class ModelGatewayEndpoints:
    """ 实例外推理入口（`model_gateway.public_url`）的各协议地址，可直接作为客户端的 Base URL

        Attributes:
            anthropic (str): Anthropic Messages（例如 Claude Code 的 `ANTHROPIC_BASE_URL`）
            chat (str): OpenAI Chat Completions 的 Base URL
            responses (str): OpenAI Responses 的 Base URL（例如 Codex）
     """

    anthropic: str
    chat: str
    responses: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        anthropic = self.anthropic

        chat = self.chat

        responses = self.responses


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "anthropic": anthropic,
            "chat": chat,
            "responses": responses,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        anthropic = d.pop("anthropic")

        chat = d.pop("chat")

        responses = d.pop("responses")

        model_gateway_endpoints = cls(
            anthropic=anthropic,
            chat=chat,
            responses=responses,
        )


        model_gateway_endpoints.additional_properties = d
        return model_gateway_endpoints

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
