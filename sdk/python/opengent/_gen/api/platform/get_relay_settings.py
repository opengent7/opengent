from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.relay_settings import RelaySettings
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/relay-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RelaySettings]]:
    if response.status_code == 200:
        response_200 = RelaySettings.from_dict(response.json())



        return response_200

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RelaySettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, RelaySettings]]:
    """ 公网中继设置

     超级管理员：公网中继（D-080）的平台开关（产品负责人 2026-10-24，确认事项 34/53、49）。`platform_entry_chooser` 决定谁可以为沙箱
    目标选择平台入口：`tenant_admin`（默认，租户管理员）、`super_admin_only`（只有超级管理员可以修改入口）、`by_plan`（套餐
    `allow_relay` 为 true 的租户的管理员可以选择中继，改回直连始终允许）。`cert_renewal` 决定中继证书的在线续期：`auto`（默认，
    由收到续期请求的 Gateway 签发并写审计）、`manual`（登记续期申请，超级管理员在 `listRelayCertRenewals` 中批准后，中继下一次
    请求时签发；批准前中继继续使用当前证书）。`relay_available` 只读，表示部署是否配置了中继地址（`tunnel.relay_entry`）。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelaySettings]]
     """


    kwargs = _get_kwargs(
        
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, RelaySettings]]:
    """ 公网中继设置

     超级管理员：公网中继（D-080）的平台开关（产品负责人 2026-10-24，确认事项 34/53、49）。`platform_entry_chooser` 决定谁可以为沙箱
    目标选择平台入口：`tenant_admin`（默认，租户管理员）、`super_admin_only`（只有超级管理员可以修改入口）、`by_plan`（套餐
    `allow_relay` 为 true 的租户的管理员可以选择中继，改回直连始终允许）。`cert_renewal` 决定中继证书的在线续期：`auto`（默认，
    由收到续期请求的 Gateway 签发并写审计）、`manual`（登记续期申请，超级管理员在 `listRelayCertRenewals` 中批准后，中继下一次
    请求时签发；批准前中继继续使用当前证书）。`relay_available` 只读，表示部署是否配置了中继地址（`tunnel.relay_entry`）。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelaySettings]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, RelaySettings]]:
    """ 公网中继设置

     超级管理员：公网中继（D-080）的平台开关（产品负责人 2026-10-24，确认事项 34/53、49）。`platform_entry_chooser` 决定谁可以为沙箱
    目标选择平台入口：`tenant_admin`（默认，租户管理员）、`super_admin_only`（只有超级管理员可以修改入口）、`by_plan`（套餐
    `allow_relay` 为 true 的租户的管理员可以选择中继，改回直连始终允许）。`cert_renewal` 决定中继证书的在线续期：`auto`（默认，
    由收到续期请求的 Gateway 签发并写审计）、`manual`（登记续期申请，超级管理员在 `listRelayCertRenewals` 中批准后，中继下一次
    请求时签发；批准前中继继续使用当前证书）。`relay_available` 只读，表示部署是否配置了中继地址（`tunnel.relay_entry`）。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelaySettings]]
     """


    kwargs = _get_kwargs(
        
    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, RelaySettings]]:
    """ 公网中继设置

     超级管理员：公网中继（D-080）的平台开关（产品负责人 2026-10-24，确认事项 34/53、49）。`platform_entry_chooser` 决定谁可以为沙箱
    目标选择平台入口：`tenant_admin`（默认，租户管理员）、`super_admin_only`（只有超级管理员可以修改入口）、`by_plan`（套餐
    `allow_relay` 为 true 的租户的管理员可以选择中继，改回直连始终允许）。`cert_renewal` 决定中继证书的在线续期：`auto`（默认，
    由收到续期请求的 Gateway 签发并写审计）、`manual`（登记续期申请，超级管理员在 `listRelayCertRenewals` 中批准后，中继下一次
    请求时签发；批准前中继继续使用当前证书）。`relay_available` 只读，表示部署是否配置了中继地址（`tunnel.relay_entry`）。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelaySettings]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
