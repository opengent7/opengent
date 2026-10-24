from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_external_pricing import ModelGatewayExternalPricing
from ...types import UNSET, Response


def _get_kwargs(
    provider: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/providers/{provider}/external-pricing".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayExternalPricing]]:
    if response.status_code == 200:
        response_200 = ModelGatewayExternalPricing.from_dict(response.json())



        return response_200

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayExternalPricing]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayExternalPricing]]:
    """ 读取后端上报的价格与倍率

     租户管理员。经 Gateway 实时读取外部后端的计费倍率（能力 `pricing.read`）：Sub2API 推理 Key 的分组、用户、生效倍率与高峰时段
    （`GET /v1/sub2api/billing`；简单模式没有，为 `unsupported`）。New API 需要 `self` 管理级别：PAT 所属用户可见的定价（`GET
    /api/pricing`）——
    各分组的倍率（`multipliers` 的 `group`）与按模型的计费参数（`models`：按 Token 的模型倍率 / 补全倍率 / 缓存倍率，或按次价格，与可用分组；
    最多 500 个）；描述、图标、标签与计费表达式不返回；定价页对普通用户关闭时为 `unsupported`。其余规则同 `external-quota`。写审计
    `getModelGatewayProviderExternalPricing`（参数只有能力、结果分类、倍率数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`U
    NAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalPricing]]
     """


    kwargs = _get_kwargs(
        provider=provider,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayExternalPricing]]:
    """ 读取后端上报的价格与倍率

     租户管理员。经 Gateway 实时读取外部后端的计费倍率（能力 `pricing.read`）：Sub2API 推理 Key 的分组、用户、生效倍率与高峰时段
    （`GET /v1/sub2api/billing`；简单模式没有，为 `unsupported`）。New API 需要 `self` 管理级别：PAT 所属用户可见的定价（`GET
    /api/pricing`）——
    各分组的倍率（`multipliers` 的 `group`）与按模型的计费参数（`models`：按 Token 的模型倍率 / 补全倍率 / 缓存倍率，或按次价格，与可用分组；
    最多 500 个）；描述、图标、标签与计费表达式不返回；定价页对普通用户关闭时为 `unsupported`。其余规则同 `external-quota`。写审计
    `getModelGatewayProviderExternalPricing`（参数只有能力、结果分类、倍率数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`U
    NAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalPricing]
     """


    return sync_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayExternalPricing]]:
    """ 读取后端上报的价格与倍率

     租户管理员。经 Gateway 实时读取外部后端的计费倍率（能力 `pricing.read`）：Sub2API 推理 Key 的分组、用户、生效倍率与高峰时段
    （`GET /v1/sub2api/billing`；简单模式没有，为 `unsupported`）。New API 需要 `self` 管理级别：PAT 所属用户可见的定价（`GET
    /api/pricing`）——
    各分组的倍率（`multipliers` 的 `group`）与按模型的计费参数（`models`：按 Token 的模型倍率 / 补全倍率 / 缓存倍率，或按次价格，与可用分组；
    最多 500 个）；描述、图标、标签与计费表达式不返回；定价页对普通用户关闭时为 `unsupported`。其余规则同 `external-quota`。写审计
    `getModelGatewayProviderExternalPricing`（参数只有能力、结果分类、倍率数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`U
    NAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalPricing]]
     """


    kwargs = _get_kwargs(
        provider=provider,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayExternalPricing]]:
    """ 读取后端上报的价格与倍率

     租户管理员。经 Gateway 实时读取外部后端的计费倍率（能力 `pricing.read`）：Sub2API 推理 Key 的分组、用户、生效倍率与高峰时段
    （`GET /v1/sub2api/billing`；简单模式没有，为 `unsupported`）。New API 需要 `self` 管理级别：PAT 所属用户可见的定价（`GET
    /api/pricing`）——
    各分组的倍率（`multipliers` 的 `group`）与按模型的计费参数（`models`：按 Token 的模型倍率 / 补全倍率 / 缓存倍率，或按次价格，与可用分组；
    最多 500 个）；描述、图标、标签与计费表达式不返回；定价页对普通用户关闭时为 `unsupported`。其余规则同 `external-quota`。写审计
    `getModelGatewayProviderExternalPricing`（参数只有能力、结果分类、倍率数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`U
    NAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalPricing]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
