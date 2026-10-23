from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.registry_token import RegistryToken
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    service: Union[Unset, str] = UNSET,
    scope: Union[Unset, list[str]] = UNSET,
    account: Union[Unset, str] = UNSET,
    client_id: Union[Unset, str] = UNSET,
    authorization: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(authorization, Unset):
        headers["Authorization"] = authorization



    

    params: dict[str, Any] = {}

    params["service"] = service

    json_scope: Union[Unset, list[str]] = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope


    params["scope"] = json_scope

    params["account"] = account

    params["client_id"] = client_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/registry/token",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RegistryToken]]:
    if response.status_code == 200:
        response_200 = RegistryToken.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RegistryToken]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    service: Union[Unset, str] = UNSET,
    scope: Union[Unset, list[str]] = UNSET,
    account: Union[Unset, str] = UNSET,
    client_id: Union[Unset, str] = UNSET,
    authorization: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RegistryToken]]:
    r""" 签发平台镜像仓库的访问令牌

     Docker Registry v2 token 协议（https://distribution.github.io/distribution/spec/auth/token/），由平台内置仓库
    （`WWW-Authenticate: Bearer realm=…/api/v1/registry/token`）与 kubelet / containerd 调用，不是给用户使用的接口。
    以 HTTP Basic 携带机器人凭据（用户名 `<租户 ID>.<凭据 ID>`，平台按\"执行目标 × 租户\"签发，写入 K8s 命名空间的
    `og-registry` Secret）。令牌只授予请求中属于本租户仓库（`<namespace>/t-<租户>/…`）与平台仓库
    （`<namespace>/platform/…`）的 `pull`；`push`、`delete`、其他租户的仓库与目录列举一律不授予（省略该项，仓库返回
    `denied`）。构建推送令牌由平台内部签发，不经此接口。错误码：`UNAUTHENTICATED`（缺少或无效的凭据、凭据已吊销或
    过期、租户已停用）、`INVALID_ARGUMENT`（scope 格式错误或 service 不匹配）、`UNAVAILABLE`（未启用内置仓库）。

    Args:
        service (Union[Unset, str]):
        scope (Union[Unset, list[str]]):
        account (Union[Unset, str]):
        client_id (Union[Unset, str]):
        authorization (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RegistryToken]]
     """


    kwargs = _get_kwargs(
        service=service,
scope=scope,
account=account,
client_id=client_id,
authorization=authorization,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    service: Union[Unset, str] = UNSET,
    scope: Union[Unset, list[str]] = UNSET,
    account: Union[Unset, str] = UNSET,
    client_id: Union[Unset, str] = UNSET,
    authorization: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RegistryToken]]:
    r""" 签发平台镜像仓库的访问令牌

     Docker Registry v2 token 协议（https://distribution.github.io/distribution/spec/auth/token/），由平台内置仓库
    （`WWW-Authenticate: Bearer realm=…/api/v1/registry/token`）与 kubelet / containerd 调用，不是给用户使用的接口。
    以 HTTP Basic 携带机器人凭据（用户名 `<租户 ID>.<凭据 ID>`，平台按\"执行目标 × 租户\"签发，写入 K8s 命名空间的
    `og-registry` Secret）。令牌只授予请求中属于本租户仓库（`<namespace>/t-<租户>/…`）与平台仓库
    （`<namespace>/platform/…`）的 `pull`；`push`、`delete`、其他租户的仓库与目录列举一律不授予（省略该项，仓库返回
    `denied`）。构建推送令牌由平台内部签发，不经此接口。错误码：`UNAUTHENTICATED`（缺少或无效的凭据、凭据已吊销或
    过期、租户已停用）、`INVALID_ARGUMENT`（scope 格式错误或 service 不匹配）、`UNAVAILABLE`（未启用内置仓库）。

    Args:
        service (Union[Unset, str]):
        scope (Union[Unset, list[str]]):
        account (Union[Unset, str]):
        client_id (Union[Unset, str]):
        authorization (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RegistryToken]
     """


    return sync_detailed(
        client=client,
service=service,
scope=scope,
account=account,
client_id=client_id,
authorization=authorization,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    service: Union[Unset, str] = UNSET,
    scope: Union[Unset, list[str]] = UNSET,
    account: Union[Unset, str] = UNSET,
    client_id: Union[Unset, str] = UNSET,
    authorization: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RegistryToken]]:
    r""" 签发平台镜像仓库的访问令牌

     Docker Registry v2 token 协议（https://distribution.github.io/distribution/spec/auth/token/），由平台内置仓库
    （`WWW-Authenticate: Bearer realm=…/api/v1/registry/token`）与 kubelet / containerd 调用，不是给用户使用的接口。
    以 HTTP Basic 携带机器人凭据（用户名 `<租户 ID>.<凭据 ID>`，平台按\"执行目标 × 租户\"签发，写入 K8s 命名空间的
    `og-registry` Secret）。令牌只授予请求中属于本租户仓库（`<namespace>/t-<租户>/…`）与平台仓库
    （`<namespace>/platform/…`）的 `pull`；`push`、`delete`、其他租户的仓库与目录列举一律不授予（省略该项，仓库返回
    `denied`）。构建推送令牌由平台内部签发，不经此接口。错误码：`UNAUTHENTICATED`（缺少或无效的凭据、凭据已吊销或
    过期、租户已停用）、`INVALID_ARGUMENT`（scope 格式错误或 service 不匹配）、`UNAVAILABLE`（未启用内置仓库）。

    Args:
        service (Union[Unset, str]):
        scope (Union[Unset, list[str]]):
        account (Union[Unset, str]):
        client_id (Union[Unset, str]):
        authorization (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RegistryToken]]
     """


    kwargs = _get_kwargs(
        service=service,
scope=scope,
account=account,
client_id=client_id,
authorization=authorization,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    service: Union[Unset, str] = UNSET,
    scope: Union[Unset, list[str]] = UNSET,
    account: Union[Unset, str] = UNSET,
    client_id: Union[Unset, str] = UNSET,
    authorization: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RegistryToken]]:
    r""" 签发平台镜像仓库的访问令牌

     Docker Registry v2 token 协议（https://distribution.github.io/distribution/spec/auth/token/），由平台内置仓库
    （`WWW-Authenticate: Bearer realm=…/api/v1/registry/token`）与 kubelet / containerd 调用，不是给用户使用的接口。
    以 HTTP Basic 携带机器人凭据（用户名 `<租户 ID>.<凭据 ID>`，平台按\"执行目标 × 租户\"签发，写入 K8s 命名空间的
    `og-registry` Secret）。令牌只授予请求中属于本租户仓库（`<namespace>/t-<租户>/…`）与平台仓库
    （`<namespace>/platform/…`）的 `pull`；`push`、`delete`、其他租户的仓库与目录列举一律不授予（省略该项，仓库返回
    `denied`）。构建推送令牌由平台内部签发，不经此接口。错误码：`UNAUTHENTICATED`（缺少或无效的凭据、凭据已吊销或
    过期、租户已停用）、`INVALID_ARGUMENT`（scope 格式错误或 service 不匹配）、`UNAVAILABLE`（未启用内置仓库）。

    Args:
        service (Union[Unset, str]):
        scope (Union[Unset, list[str]]):
        account (Union[Unset, str]):
        client_id (Union[Unset, str]):
        authorization (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RegistryToken]
     """


    return (await asyncio_detailed(
        client=client,
service=service,
scope=scope,
account=account,
client_id=client_id,
authorization=authorization,

    )).parsed
