from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_ide import InstanceIde
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:open-ide".format(instance=instance,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceIde]]:
    if response.status_code == 200:
        response_200 = InstanceIde.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceIde]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceIde]]:
    """ 在浏览器中打开 IDE

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    IDE 联动（M6 C17）。只有实例所有者以登录会话调用，服务账号与个人 API Token 不能调用（`PERMISSION_DENIED`）；受控访问与只读分享的
    持有人不能打开。实例须在运行中，且 Runtime 声明了 `ide:code-server`，否则返回 `INVALID_STATE`（Runtime 不支持时
    `details.reason=runtime_unsupported`）。平台经 Runtime Agent 让实例内的 og-init 以 agent 身份在回环端口按需启动 code-
    server
    （已在运行时直接复用；没有连接 30 分钟后自动退出，工作区为 `/workspace`，用户数据在家目录的持久卷上），然后按端口预览
    （`openInstancePreview`）签发同样的一次性票据与预览地址：60 秒内打开后 Gateway 建立 `og_pv` Cookie 并跳转到 IDE 首页。
    平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`；实例内无法启动 code-server 时返回 `INSTANCE_UNAVAILABLE`。
    租户安全策略的 `ide_terminal_env` / `ide_extension_marketplace` 不是默认值而实例的 Runtime Agent 不支持这些设置时返回
    `INVALID_STATE`（`details.reason=runtime_upgrade_required`，升级实例的 Runtime 后可用），不启动 code-server。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID_STATE`、`INSTANCE_U
    NAVAILABLE`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceIde]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceIde]]:
    """ 在浏览器中打开 IDE

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    IDE 联动（M6 C17）。只有实例所有者以登录会话调用，服务账号与个人 API Token 不能调用（`PERMISSION_DENIED`）；受控访问与只读分享的
    持有人不能打开。实例须在运行中，且 Runtime 声明了 `ide:code-server`，否则返回 `INVALID_STATE`（Runtime 不支持时
    `details.reason=runtime_unsupported`）。平台经 Runtime Agent 让实例内的 og-init 以 agent 身份在回环端口按需启动 code-
    server
    （已在运行时直接复用；没有连接 30 分钟后自动退出，工作区为 `/workspace`，用户数据在家目录的持久卷上），然后按端口预览
    （`openInstancePreview`）签发同样的一次性票据与预览地址：60 秒内打开后 Gateway 建立 `og_pv` Cookie 并跳转到 IDE 首页。
    平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`；实例内无法启动 code-server 时返回 `INSTANCE_UNAVAILABLE`。
    租户安全策略的 `ide_terminal_env` / `ide_extension_marketplace` 不是默认值而实例的 Runtime Agent 不支持这些设置时返回
    `INVALID_STATE`（`details.reason=runtime_upgrade_required`，升级实例的 Runtime 后可用），不启动 code-server。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID_STATE`、`INSTANCE_U
    NAVAILABLE`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceIde]
     """


    return sync_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceIde]]:
    """ 在浏览器中打开 IDE

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    IDE 联动（M6 C17）。只有实例所有者以登录会话调用，服务账号与个人 API Token 不能调用（`PERMISSION_DENIED`）；受控访问与只读分享的
    持有人不能打开。实例须在运行中，且 Runtime 声明了 `ide:code-server`，否则返回 `INVALID_STATE`（Runtime 不支持时
    `details.reason=runtime_unsupported`）。平台经 Runtime Agent 让实例内的 og-init 以 agent 身份在回环端口按需启动 code-
    server
    （已在运行时直接复用；没有连接 30 分钟后自动退出，工作区为 `/workspace`，用户数据在家目录的持久卷上），然后按端口预览
    （`openInstancePreview`）签发同样的一次性票据与预览地址：60 秒内打开后 Gateway 建立 `og_pv` Cookie 并跳转到 IDE 首页。
    平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`；实例内无法启动 code-server 时返回 `INSTANCE_UNAVAILABLE`。
    租户安全策略的 `ide_terminal_env` / `ide_extension_marketplace` 不是默认值而实例的 Runtime Agent 不支持这些设置时返回
    `INVALID_STATE`（`details.reason=runtime_upgrade_required`，升级实例的 Runtime 后可用），不启动 code-server。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID_STATE`、`INSTANCE_U
    NAVAILABLE`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceIde]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceIde]]:
    """ 在浏览器中打开 IDE

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    IDE 联动（M6 C17）。只有实例所有者以登录会话调用，服务账号与个人 API Token 不能调用（`PERMISSION_DENIED`）；受控访问与只读分享的
    持有人不能打开。实例须在运行中，且 Runtime 声明了 `ide:code-server`，否则返回 `INVALID_STATE`（Runtime 不支持时
    `details.reason=runtime_unsupported`）。平台经 Runtime Agent 让实例内的 og-init 以 agent 身份在回环端口按需启动 code-
    server
    （已在运行时直接复用；没有连接 30 分钟后自动退出，工作区为 `/workspace`，用户数据在家目录的持久卷上），然后按端口预览
    （`openInstancePreview`）签发同样的一次性票据与预览地址：60 秒内打开后 Gateway 建立 `og_pv` Cookie 并跳转到 IDE 首页。
    平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`；实例内无法启动 code-server 时返回 `INSTANCE_UNAVAILABLE`。
    租户安全策略的 `ide_terminal_env` / `ide_extension_marketplace` 不是默认值而实例的 Runtime Agent 不支持这些设置时返回
    `INVALID_STATE`（`details.reason=runtime_upgrade_required`，升级实例的 Runtime 后可用），不启动 code-server。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID_STATE`、`INSTANCE_U
    NAVAILABLE`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceIde]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
