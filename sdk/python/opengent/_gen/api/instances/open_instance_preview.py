from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.open_instance_preview_body import OpenInstancePreviewBody
from ...models.open_instance_preview_response_201 import OpenInstancePreviewResponse201
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    body: OpenInstancePreviewBody,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}/previews".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, OpenInstancePreviewResponse201]]:
    if response.status_code == 201:
        response_201 = OpenInstancePreviewResponse201.from_dict(response.json())



        return response_201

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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, OpenInstancePreviewResponse201]]:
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
    body: OpenInstancePreviewBody,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OpenInstancePreviewResponse201]]:
    """ 打开端口预览

     端口预览（需求文档 §7.2，M6 P）。本接口返回仅展示一次的凭据，不缓存或重放响应。只有实例所有者可以调用，实例须在运行中。
    返回 `https://{port}-{instance}.{preview_domain}/_og/preview-session?og_ticket=…`：60 秒内打开后，Gateway
    建立绑定实例、
    端口与当前登录会话的 `og_pv` Cookie（host-only，SameSite=Lax），然后跳转到预览首页，请求转发到实例内 `127.0.0.1:{port}`。
    受控访问与只读分享不能打开预览。平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（端口不在
    1024–65535）、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (OpenInstancePreviewBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OpenInstancePreviewResponse201]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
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
    body: OpenInstancePreviewBody,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OpenInstancePreviewResponse201]]:
    """ 打开端口预览

     端口预览（需求文档 §7.2，M6 P）。本接口返回仅展示一次的凭据，不缓存或重放响应。只有实例所有者可以调用，实例须在运行中。
    返回 `https://{port}-{instance}.{preview_domain}/_og/preview-session?og_ticket=…`：60 秒内打开后，Gateway
    建立绑定实例、
    端口与当前登录会话的 `og_pv` Cookie（host-only，SameSite=Lax），然后跳转到预览首页，请求转发到实例内 `127.0.0.1:{port}`。
    受控访问与只读分享不能打开预览。平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（端口不在
    1024–65535）、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (OpenInstancePreviewBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OpenInstancePreviewResponse201]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: OpenInstancePreviewBody,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OpenInstancePreviewResponse201]]:
    """ 打开端口预览

     端口预览（需求文档 §7.2，M6 P）。本接口返回仅展示一次的凭据，不缓存或重放响应。只有实例所有者可以调用，实例须在运行中。
    返回 `https://{port}-{instance}.{preview_domain}/_og/preview-session?og_ticket=…`：60 秒内打开后，Gateway
    建立绑定实例、
    端口与当前登录会话的 `og_pv` Cookie（host-only，SameSite=Lax），然后跳转到预览首页，请求转发到实例内 `127.0.0.1:{port}`。
    受控访问与只读分享不能打开预览。平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（端口不在
    1024–65535）、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (OpenInstancePreviewBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OpenInstancePreviewResponse201]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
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
    body: OpenInstancePreviewBody,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OpenInstancePreviewResponse201]]:
    """ 打开端口预览

     端口预览（需求文档 §7.2，M6 P）。本接口返回仅展示一次的凭据，不缓存或重放响应。只有实例所有者可以调用，实例须在运行中。
    返回 `https://{port}-{instance}.{preview_domain}/_og/preview-session?og_ticket=…`：60 秒内打开后，Gateway
    建立绑定实例、
    端口与当前登录会话的 `og_pv` Cookie（host-only，SameSite=Lax），然后跳转到预览首页，请求转发到实例内 `127.0.0.1:{port}`。
    受控访问与只读分享不能打开预览。平台未配置 `http.preview_domain` 时返回 `UNAVAILABLE`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（端口不在
    1024–65535）、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (OpenInstancePreviewBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OpenInstancePreviewResponse201]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
