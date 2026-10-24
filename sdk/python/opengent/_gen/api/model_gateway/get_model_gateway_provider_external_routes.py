from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_external_routes import ModelGatewayExternalRoutes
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
        "url": "/model-gateway/providers/{provider}/external-routes".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayExternalRoutes]]:
    if response.status_code == 200:
        response_200 = ModelGatewayExternalRoutes.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayExternalRoutes]]:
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

) -> Response[Union[ErrorBody, ModelGatewayExternalRoutes]]:
    """ 读取后端的分组与可用模型

     租户管理员。经 Gateway 实时读取外部后端的分组 / 路由（能力 `routes.read`）：New API 需要 `self` 管理级别——管理 PAT 所属用户可用的分组及其倍率
    （`GET /api/user/self/groups`，自动分组没有固定倍率）与这些分组中启用的模型名（`GET /api/user/models`，最多 500 个）；分组描述不返回。只读，
    不改变 OpenGent 的路由组与模型目录。连接具备 `dedicated` 级别时：New API 读全部分组名（`GET /api/group/`，没有倍率）与启用渠道的模型
    （`GET /api/channel/models_enabled`）；Sub2API 读连接分组（`GET
    /api/v1/admin/groups/{id}`：名称、平台、状态、倍率与启用时的模型白名单）。
    其余规则同 `external-quota`：后端上报、只有白名单字段、能力不可用时不调用 Gateway、读取失败也是 `200`。写审计
    `getModelGatewayProviderExternalRoutes`（参数只有能力、结果分类、分组数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UN
    AVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalRoutes]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalRoutes]]:
    """ 读取后端的分组与可用模型

     租户管理员。经 Gateway 实时读取外部后端的分组 / 路由（能力 `routes.read`）：New API 需要 `self` 管理级别——管理 PAT 所属用户可用的分组及其倍率
    （`GET /api/user/self/groups`，自动分组没有固定倍率）与这些分组中启用的模型名（`GET /api/user/models`，最多 500 个）；分组描述不返回。只读，
    不改变 OpenGent 的路由组与模型目录。连接具备 `dedicated` 级别时：New API 读全部分组名（`GET /api/group/`，没有倍率）与启用渠道的模型
    （`GET /api/channel/models_enabled`）；Sub2API 读连接分组（`GET
    /api/v1/admin/groups/{id}`：名称、平台、状态、倍率与启用时的模型白名单）。
    其余规则同 `external-quota`：后端上报、只有白名单字段、能力不可用时不调用 Gateway、读取失败也是 `200`。写审计
    `getModelGatewayProviderExternalRoutes`（参数只有能力、结果分类、分组数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UN
    AVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalRoutes]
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

) -> Response[Union[ErrorBody, ModelGatewayExternalRoutes]]:
    """ 读取后端的分组与可用模型

     租户管理员。经 Gateway 实时读取外部后端的分组 / 路由（能力 `routes.read`）：New API 需要 `self` 管理级别——管理 PAT 所属用户可用的分组及其倍率
    （`GET /api/user/self/groups`，自动分组没有固定倍率）与这些分组中启用的模型名（`GET /api/user/models`，最多 500 个）；分组描述不返回。只读，
    不改变 OpenGent 的路由组与模型目录。连接具备 `dedicated` 级别时：New API 读全部分组名（`GET /api/group/`，没有倍率）与启用渠道的模型
    （`GET /api/channel/models_enabled`）；Sub2API 读连接分组（`GET
    /api/v1/admin/groups/{id}`：名称、平台、状态、倍率与启用时的模型白名单）。
    其余规则同 `external-quota`：后端上报、只有白名单字段、能力不可用时不调用 Gateway、读取失败也是 `200`。写审计
    `getModelGatewayProviderExternalRoutes`（参数只有能力、结果分类、分组数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UN
    AVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalRoutes]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalRoutes]]:
    """ 读取后端的分组与可用模型

     租户管理员。经 Gateway 实时读取外部后端的分组 / 路由（能力 `routes.read`）：New API 需要 `self` 管理级别——管理 PAT 所属用户可用的分组及其倍率
    （`GET /api/user/self/groups`，自动分组没有固定倍率）与这些分组中启用的模型名（`GET /api/user/models`，最多 500 个）；分组描述不返回。只读，
    不改变 OpenGent 的路由组与模型目录。连接具备 `dedicated` 级别时：New API 读全部分组名（`GET /api/group/`，没有倍率）与启用渠道的模型
    （`GET /api/channel/models_enabled`）；Sub2API 读连接分组（`GET
    /api/v1/admin/groups/{id}`：名称、平台、状态、倍率与启用时的模型白名单）。
    其余规则同 `external-quota`：后端上报、只有白名单字段、能力不可用时不调用 Gateway、读取失败也是 `200`。写审计
    `getModelGatewayProviderExternalRoutes`（参数只有能力、结果分类、分组数与模型数）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UN
    AVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalRoutes]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
