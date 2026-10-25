from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_logs import InstanceLogs
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    tail: Union[Unset, int] = 200,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["tail"] = tail


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances/{instance}/logs".format(instance=instance,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceLogs]]:
    if response.status_code == 200:
        response_200 = InstanceLogs.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceLogs]]:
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
    tail: Union[Unset, int] = 200,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceLogs]]:
    r""" 实例的 Runtime 系统日志

     所在项目的项目管理员或租户管理员（需求文档 §10.2.3\"Runtime 运行日志\"）；实例所有者（非管理员）`PERMISSION_DENIED`。
    返回实例内 og-init、Runtime Agent 与 T3 Runtime 写到标准输出的最近 `tail` 行系统日志（旧的在前），与节点日志采集看到的
    内容相同：只含系统日志，不含会话正文、提示词、文件内容与密钥（需求文档 §4.2、§13.2，R12）。日志只在实例内存中保留最近
    2000 行（每行至多 2 KiB），实例重启后清空；平台不保存。`truncated` 表示更早的行没有返回。实例须在运行中，否则
    `INVALID_STATE`（`details.reason=not_running`）；实例的 Runtime 版本不提供日志时 `INVALID_STATE`
    （`details.reason=runtime_unsupported`，升级 Runtime 后可用）；Runtime Agent 不可达时 `INSTANCE_UNAVAILABLE`。
    对所有执行目标统一经 Runtime Agent 读取。平台设置 `redact_secrets`（`updateInstanceLogSettings`，第 228 项，默认关闭）开启时，
    返回前把格式已知的 Key 与令牌（模型供应商 Key、GitHub / AWS / Google / Slack 令牌、JWT、Bearer 凭据、OpenGent 的 `og*_` 令牌与
    `ogvk.` 模型 Key）替换为 `[REDACTED]`，`redactions` 为替换次数；这只是尽力而为，格式未知的密钥挡不住。
    读取写审计 `getInstanceLogs`（参数只有行数与替换次数）。
    错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        tail (Union[Unset, int]):  Default: 200.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceLogs]]
     """


    kwargs = _get_kwargs(
        instance=instance,
tail=tail,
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
    tail: Union[Unset, int] = 200,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceLogs]]:
    r""" 实例的 Runtime 系统日志

     所在项目的项目管理员或租户管理员（需求文档 §10.2.3\"Runtime 运行日志\"）；实例所有者（非管理员）`PERMISSION_DENIED`。
    返回实例内 og-init、Runtime Agent 与 T3 Runtime 写到标准输出的最近 `tail` 行系统日志（旧的在前），与节点日志采集看到的
    内容相同：只含系统日志，不含会话正文、提示词、文件内容与密钥（需求文档 §4.2、§13.2，R12）。日志只在实例内存中保留最近
    2000 行（每行至多 2 KiB），实例重启后清空；平台不保存。`truncated` 表示更早的行没有返回。实例须在运行中，否则
    `INVALID_STATE`（`details.reason=not_running`）；实例的 Runtime 版本不提供日志时 `INVALID_STATE`
    （`details.reason=runtime_unsupported`，升级 Runtime 后可用）；Runtime Agent 不可达时 `INSTANCE_UNAVAILABLE`。
    对所有执行目标统一经 Runtime Agent 读取。平台设置 `redact_secrets`（`updateInstanceLogSettings`，第 228 项，默认关闭）开启时，
    返回前把格式已知的 Key 与令牌（模型供应商 Key、GitHub / AWS / Google / Slack 令牌、JWT、Bearer 凭据、OpenGent 的 `og*_` 令牌与
    `ogvk.` 模型 Key）替换为 `[REDACTED]`，`redactions` 为替换次数；这只是尽力而为，格式未知的密钥挡不住。
    读取写审计 `getInstanceLogs`（参数只有行数与替换次数）。
    错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        tail (Union[Unset, int]):  Default: 200.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceLogs]
     """


    return sync_detailed(
        instance=instance,
client=client,
tail=tail,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    tail: Union[Unset, int] = 200,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceLogs]]:
    r""" 实例的 Runtime 系统日志

     所在项目的项目管理员或租户管理员（需求文档 §10.2.3\"Runtime 运行日志\"）；实例所有者（非管理员）`PERMISSION_DENIED`。
    返回实例内 og-init、Runtime Agent 与 T3 Runtime 写到标准输出的最近 `tail` 行系统日志（旧的在前），与节点日志采集看到的
    内容相同：只含系统日志，不含会话正文、提示词、文件内容与密钥（需求文档 §4.2、§13.2，R12）。日志只在实例内存中保留最近
    2000 行（每行至多 2 KiB），实例重启后清空；平台不保存。`truncated` 表示更早的行没有返回。实例须在运行中，否则
    `INVALID_STATE`（`details.reason=not_running`）；实例的 Runtime 版本不提供日志时 `INVALID_STATE`
    （`details.reason=runtime_unsupported`，升级 Runtime 后可用）；Runtime Agent 不可达时 `INSTANCE_UNAVAILABLE`。
    对所有执行目标统一经 Runtime Agent 读取。平台设置 `redact_secrets`（`updateInstanceLogSettings`，第 228 项，默认关闭）开启时，
    返回前把格式已知的 Key 与令牌（模型供应商 Key、GitHub / AWS / Google / Slack 令牌、JWT、Bearer 凭据、OpenGent 的 `og*_` 令牌与
    `ogvk.` 模型 Key）替换为 `[REDACTED]`，`redactions` 为替换次数；这只是尽力而为，格式未知的密钥挡不住。
    读取写审计 `getInstanceLogs`（参数只有行数与替换次数）。
    错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        tail (Union[Unset, int]):  Default: 200.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceLogs]]
     """


    kwargs = _get_kwargs(
        instance=instance,
tail=tail,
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
    tail: Union[Unset, int] = 200,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceLogs]]:
    r""" 实例的 Runtime 系统日志

     所在项目的项目管理员或租户管理员（需求文档 §10.2.3\"Runtime 运行日志\"）；实例所有者（非管理员）`PERMISSION_DENIED`。
    返回实例内 og-init、Runtime Agent 与 T3 Runtime 写到标准输出的最近 `tail` 行系统日志（旧的在前），与节点日志采集看到的
    内容相同：只含系统日志，不含会话正文、提示词、文件内容与密钥（需求文档 §4.2、§13.2，R12）。日志只在实例内存中保留最近
    2000 行（每行至多 2 KiB），实例重启后清空；平台不保存。`truncated` 表示更早的行没有返回。实例须在运行中，否则
    `INVALID_STATE`（`details.reason=not_running`）；实例的 Runtime 版本不提供日志时 `INVALID_STATE`
    （`details.reason=runtime_unsupported`，升级 Runtime 后可用）；Runtime Agent 不可达时 `INSTANCE_UNAVAILABLE`。
    对所有执行目标统一经 Runtime Agent 读取。平台设置 `redact_secrets`（`updateInstanceLogSettings`，第 228 项，默认关闭）开启时，
    返回前把格式已知的 Key 与令牌（模型供应商 Key、GitHub / AWS / Google / Slack 令牌、JWT、Bearer 凭据、OpenGent 的 `og*_` 令牌与
    `ogvk.` 模型 Key）替换为 `[REDACTED]`，`redactions` 为替换次数；这只是尽力而为，格式未知的密钥挡不住。
    读取写审计 `getInstanceLogs`（参数只有行数与替换次数）。
    错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        tail (Union[Unset, int]):  Default: 200.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceLogs]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
tail=tail,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
