from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_external_accounts import ModelGatewayExternalAccounts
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
        "url": "/model-gateway/providers/{provider}/external-accounts".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayExternalAccounts]]:
    if response.status_code == 200:
        response_200 = ModelGatewayExternalAccounts.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayExternalAccounts]]:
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

) -> Response[Union[ErrorBody, ModelGatewayExternalAccounts]]:
    """ 读取后端的上游账户

     租户管理员。经 Gateway 实时读取外部后端的上游账户 / 渠道（能力 `accounts.read`，`dedicated` 级别）：CLIProxyAPI 的凭据列表
    （`GET /v8/management/credentials`）、Sub2API 连接分组的账户（`GET
    /api/v1/admin/accounts?group=…&lite=true`）、New API 的渠道
    （`GET /api/channel/`，管理员 PAT 的 `channel:read`）。只返回摘要后的 ID、脱敏标签、供应商、类型、状态与冷却 / 限流时间、请求计数
    （产品决定 161）；邮箱、project_id、id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址不返回。连接不具备 dedicated 级别
    （没有申请、探测未通过、平台未允许、租户未确认、平台自带的后端）时不调用 Gateway，返回 `isolation_required` 或
    `management_not_configured`；每次读取前重新做跨租户唯一性检查，冲突时为 `isolation_required`（审计带 `shared_backend`）。其余规则同
    `external-quota`：后端上报、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalAccounts`（参数只有能力、结果
    分类与数量）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalAccounts]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalAccounts]]:
    """ 读取后端的上游账户

     租户管理员。经 Gateway 实时读取外部后端的上游账户 / 渠道（能力 `accounts.read`，`dedicated` 级别）：CLIProxyAPI 的凭据列表
    （`GET /v8/management/credentials`）、Sub2API 连接分组的账户（`GET
    /api/v1/admin/accounts?group=…&lite=true`）、New API 的渠道
    （`GET /api/channel/`，管理员 PAT 的 `channel:read`）。只返回摘要后的 ID、脱敏标签、供应商、类型、状态与冷却 / 限流时间、请求计数
    （产品决定 161）；邮箱、project_id、id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址不返回。连接不具备 dedicated 级别
    （没有申请、探测未通过、平台未允许、租户未确认、平台自带的后端）时不调用 Gateway，返回 `isolation_required` 或
    `management_not_configured`；每次读取前重新做跨租户唯一性检查，冲突时为 `isolation_required`（审计带 `shared_backend`）。其余规则同
    `external-quota`：后端上报、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalAccounts`（参数只有能力、结果
    分类与数量）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalAccounts]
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

) -> Response[Union[ErrorBody, ModelGatewayExternalAccounts]]:
    """ 读取后端的上游账户

     租户管理员。经 Gateway 实时读取外部后端的上游账户 / 渠道（能力 `accounts.read`，`dedicated` 级别）：CLIProxyAPI 的凭据列表
    （`GET /v8/management/credentials`）、Sub2API 连接分组的账户（`GET
    /api/v1/admin/accounts?group=…&lite=true`）、New API 的渠道
    （`GET /api/channel/`，管理员 PAT 的 `channel:read`）。只返回摘要后的 ID、脱敏标签、供应商、类型、状态与冷却 / 限流时间、请求计数
    （产品决定 161）；邮箱、project_id、id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址不返回。连接不具备 dedicated 级别
    （没有申请、探测未通过、平台未允许、租户未确认、平台自带的后端）时不调用 Gateway，返回 `isolation_required` 或
    `management_not_configured`；每次读取前重新做跨租户唯一性检查，冲突时为 `isolation_required`（审计带 `shared_backend`）。其余规则同
    `external-quota`：后端上报、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalAccounts`（参数只有能力、结果
    分类与数量）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalAccounts]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalAccounts]]:
    """ 读取后端的上游账户

     租户管理员。经 Gateway 实时读取外部后端的上游账户 / 渠道（能力 `accounts.read`，`dedicated` 级别）：CLIProxyAPI 的凭据列表
    （`GET /v8/management/credentials`）、Sub2API 连接分组的账户（`GET
    /api/v1/admin/accounts?group=…&lite=true`）、New API 的渠道
    （`GET /api/channel/`，管理员 PAT 的 `channel:read`）。只返回摘要后的 ID、脱敏标签、供应商、类型、状态与冷却 / 限流时间、请求计数
    （产品决定 161）；邮箱、project_id、id_token 声明、账户标识、文件路径、错误文本、凭据与上游地址不返回。连接不具备 dedicated 级别
    （没有申请、探测未通过、平台未允许、租户未确认、平台自带的后端）时不调用 Gateway，返回 `isolation_required` 或
    `management_not_configured`；每次读取前重新做跨租户唯一性检查，冲突时为 `isolation_required`（审计带 `shared_backend`）。其余规则同
    `external-quota`：后端上报、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalAccounts`（参数只有能力、结果
    分类与数量）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalAccounts]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
