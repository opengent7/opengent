from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_preset_list import EgressPresetList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/egress-presets",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressPresetList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressPresetList.from_dict(response.json())



        return response_200

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressPresetList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[EgressPresetList, ErrorBody]]:
    """ 内置出站预设

     内置预设及其状态（默认全部启用）：模型供应商（按租户已配置的供应商生成）、Agent 制品（按租户已启用的 ACP Agent
    生成：npm 制品为平台配置的 npm 源，二进制制品为下载地址的主机）、Agent 服务端点、Git 托管、包管理器、系统软件源。租户成员可以查看。错误码：`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressPresetList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[EgressPresetList, ErrorBody]]:
    """ 内置出站预设

     内置预设及其状态（默认全部启用）：模型供应商（按租户已配置的供应商生成）、Agent 制品（按租户已启用的 ACP Agent
    生成：npm 制品为平台配置的 npm 源，二进制制品为下载地址的主机）、Agent 服务端点、Git 托管、包管理器、系统软件源。租户成员可以查看。错误码：`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressPresetList, ErrorBody]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[EgressPresetList, ErrorBody]]:
    """ 内置出站预设

     内置预设及其状态（默认全部启用）：模型供应商（按租户已配置的供应商生成）、Agent 制品（按租户已启用的 ACP Agent
    生成：npm 制品为平台配置的 npm 源，二进制制品为下载地址的主机）、Agent 服务端点、Git 托管、包管理器、系统软件源。租户成员可以查看。错误码：`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressPresetList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[EgressPresetList, ErrorBody]]:
    """ 内置出站预设

     内置预设及其状态（默认全部启用）：模型供应商（按租户已配置的供应商生成）、Agent 制品（按租户已启用的 ACP Agent
    生成：npm 制品为平台配置的 npm 源，二进制制品为下载地址的主机）、Agent 服务端点、Git 托管、包管理器、系统软件源。租户成员可以查看。错误码：`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressPresetList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
