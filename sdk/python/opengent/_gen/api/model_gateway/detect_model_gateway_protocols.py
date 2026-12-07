from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.detect_model_gateway_protocols_request import (
    DetectModelGatewayProtocolsRequest,
)
from ...models.detect_model_gateway_protocols_response import (
    DetectModelGatewayProtocolsResponse,
)
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: DetectModelGatewayProtocolsRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers:detect-protocols",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    if response.status_code == 200:
        response_200 = DetectModelGatewayProtocolsResponse.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 429:
        response_429 = ErrorBody.from_dict(response.json())



        return response_429

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: DetectModelGatewayProtocolsRequest,
    x_open_gent_tenant: str,

) -> Response[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    """ 探测上游支持的协议与逐模型协议兼容性

     租户管理员。用于新增或编辑自有供应商时实时探测上游支持 OpenAI Chat、OpenAI Responses 与 Anthropic Messages 中的哪些协议，
    以及（可选）逐个检测已选模型在不同协议下的兼容性（最多 12 个模型）。
    探测在 Gateway 内存中执行：支持传入已保存的 `provider_id`（复用已存凭据）或在保存前传入瞬态地址与 `api_key`（不落盘、不进日志，
    返回前立即清零，不进入幂等缓存）。控制面与 Gateway 双层校验目标地址，拒绝云元数据、链路本地与回环地址。
    响应不回显上游原始错误正文，失败时不返回耗时以避免内网时序探测。按租户限流，写审计 `detectModelGatewayProtocols`（只记主机与结果分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (DetectModelGatewayProtocolsRequest): 探测上游支持的协议（可选对已选模型逐个探测，D-124）；可提供已保存的
            `provider_id` 或保存前的瞬态地址与 `api_key`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: DetectModelGatewayProtocolsRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    """ 探测上游支持的协议与逐模型协议兼容性

     租户管理员。用于新增或编辑自有供应商时实时探测上游支持 OpenAI Chat、OpenAI Responses 与 Anthropic Messages 中的哪些协议，
    以及（可选）逐个检测已选模型在不同协议下的兼容性（最多 12 个模型）。
    探测在 Gateway 内存中执行：支持传入已保存的 `provider_id`（复用已存凭据）或在保存前传入瞬态地址与 `api_key`（不落盘、不进日志，
    返回前立即清零，不进入幂等缓存）。控制面与 Gateway 双层校验目标地址，拒绝云元数据、链路本地与回环地址。
    响应不回显上游原始错误正文，失败时不返回耗时以避免内网时序探测。按租户限流，写审计 `detectModelGatewayProtocols`（只记主机与结果分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (DetectModelGatewayProtocolsRequest): 探测上游支持的协议（可选对已选模型逐个探测，D-124）；可提供已保存的
            `provider_id` 或保存前的瞬态地址与 `api_key`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DetectModelGatewayProtocolsResponse, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: DetectModelGatewayProtocolsRequest,
    x_open_gent_tenant: str,

) -> Response[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    """ 探测上游支持的协议与逐模型协议兼容性

     租户管理员。用于新增或编辑自有供应商时实时探测上游支持 OpenAI Chat、OpenAI Responses 与 Anthropic Messages 中的哪些协议，
    以及（可选）逐个检测已选模型在不同协议下的兼容性（最多 12 个模型）。
    探测在 Gateway 内存中执行：支持传入已保存的 `provider_id`（复用已存凭据）或在保存前传入瞬态地址与 `api_key`（不落盘、不进日志，
    返回前立即清零，不进入幂等缓存）。控制面与 Gateway 双层校验目标地址，拒绝云元数据、链路本地与回环地址。
    响应不回显上游原始错误正文，失败时不返回耗时以避免内网时序探测。按租户限流，写审计 `detectModelGatewayProtocols`（只记主机与结果分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (DetectModelGatewayProtocolsRequest): 探测上游支持的协议（可选对已选模型逐个探测，D-124）；可提供已保存的
            `provider_id` 或保存前的瞬态地址与 `api_key`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: DetectModelGatewayProtocolsRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[DetectModelGatewayProtocolsResponse, ErrorBody]]:
    """ 探测上游支持的协议与逐模型协议兼容性

     租户管理员。用于新增或编辑自有供应商时实时探测上游支持 OpenAI Chat、OpenAI Responses 与 Anthropic Messages 中的哪些协议，
    以及（可选）逐个检测已选模型在不同协议下的兼容性（最多 12 个模型）。
    探测在 Gateway 内存中执行：支持传入已保存的 `provider_id`（复用已存凭据）或在保存前传入瞬态地址与 `api_key`（不落盘、不进日志，
    返回前立即清零，不进入幂等缓存）。控制面与 Gateway 双层校验目标地址，拒绝云元数据、链路本地与回环地址。
    响应不回显上游原始错误正文，失败时不返回耗时以避免内网时序探测。按租户限流，写审计 `detectModelGatewayProtocols`（只记主机与结果分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (DetectModelGatewayProtocolsRequest): 探测上游支持的协议（可选对已选模型逐个探测，D-124）；可提供已保存的
            `provider_id` 或保存前的瞬态地址与 `api_key`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DetectModelGatewayProtocolsResponse, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
