from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.capability_egress_list import CapabilityEgressList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plugin: str,
    *,
    version_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["version_id"] = version_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/agent-plugins/{plugin}/egress".format(plugin=plugin,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CapabilityEgressList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    version_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    r""" Agent 插件需要的出站域名

     Agent 插件访问的远程域名及其在出站白名单中的状态（需求文档 §9.8\"密钥与网络\"、§8.6.7）。`status`：`allowed`
    已被白名单（租户规则、预设或本项目规则）放行；`pending` 项目的放行申请等待租户管理员审批；`missing` 尚未放行；
    `denied` 被拒绝规则拦截（需要先修改拒绝规则）。
    可以维护该条目的人可以查看。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        version_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityEgressList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
version_id=version_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    version_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    r""" Agent 插件需要的出站域名

     Agent 插件访问的远程域名及其在出站白名单中的状态（需求文档 §9.8\"密钥与网络\"、§8.6.7）。`status`：`allowed`
    已被白名单（租户规则、预设或本项目规则）放行；`pending` 项目的放行申请等待租户管理员审批；`missing` 尚未放行；
    `denied` 被拒绝规则拦截（需要先修改拒绝规则）。
    可以维护该条目的人可以查看。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        version_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityEgressList, ErrorBody]
     """


    return sync_detailed(
        plugin=plugin,
client=client,
version_id=version_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    version_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    r""" Agent 插件需要的出站域名

     Agent 插件访问的远程域名及其在出站白名单中的状态（需求文档 §9.8\"密钥与网络\"、§8.6.7）。`status`：`allowed`
    已被白名单（租户规则、预设或本项目规则）放行；`pending` 项目的放行申请等待租户管理员审批；`missing` 尚未放行；
    `denied` 被拒绝规则拦截（需要先修改拒绝规则）。
    可以维护该条目的人可以查看。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        version_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityEgressList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
version_id=version_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    version_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    r""" Agent 插件需要的出站域名

     Agent 插件访问的远程域名及其在出站白名单中的状态（需求文档 §9.8\"密钥与网络\"、§8.6.7）。`status`：`allowed`
    已被白名单（租户规则、预设或本项目规则）放行；`pending` 项目的放行申请等待租户管理员审批；`missing` 尚未放行；
    `denied` 被拒绝规则拦截（需要先修改拒绝规则）。
    可以维护该条目的人可以查看。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        version_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityEgressList, ErrorBody]
     """


    return (await asyncio_detailed(
        plugin=plugin,
client=client,
version_id=version_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
