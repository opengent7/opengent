from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sandbox_driver_settings import SandboxDriverSettings
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/sandbox-driver-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    if response.status_code == 200:
        response_200 = SandboxDriverSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    """ 平台提供的沙箱驱动

     超级管理员（D-083；用户待确认第 119、126 项）：哪些已注册的沙箱驱动提供给租户新建目标。默认提供全部已注册的驱动（包括只在替身上
    验证过的 `vercel`、`daytona`）；`hidden_drivers` 中的驱动不出现在 `listSandboxDrivers` 中，新建目标返回 `INVALID_ARGUMENT`
    （`details.reason=driver_not_offered`），已有目标与其上的实例照常工作（机器详情 `sandbox.driver_offered=false`）。
    `registered_drivers` 只读，是部署中注册的驱动。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxDriverSettings]]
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

) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    """ 平台提供的沙箱驱动

     超级管理员（D-083；用户待确认第 119、126 项）：哪些已注册的沙箱驱动提供给租户新建目标。默认提供全部已注册的驱动（包括只在替身上
    验证过的 `vercel`、`daytona`）；`hidden_drivers` 中的驱动不出现在 `listSandboxDrivers` 中，新建目标返回 `INVALID_ARGUMENT`
    （`details.reason=driver_not_offered`），已有目标与其上的实例照常工作（机器详情 `sandbox.driver_offered=false`）。
    `registered_drivers` 只读，是部署中注册的驱动。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxDriverSettings]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    """ 平台提供的沙箱驱动

     超级管理员（D-083；用户待确认第 119、126 项）：哪些已注册的沙箱驱动提供给租户新建目标。默认提供全部已注册的驱动（包括只在替身上
    验证过的 `vercel`、`daytona`）；`hidden_drivers` 中的驱动不出现在 `listSandboxDrivers` 中，新建目标返回 `INVALID_ARGUMENT`
    （`details.reason=driver_not_offered`），已有目标与其上的实例照常工作（机器详情 `sandbox.driver_offered=false`）。
    `registered_drivers` 只读，是部署中注册的驱动。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxDriverSettings]]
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

) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    """ 平台提供的沙箱驱动

     超级管理员（D-083；用户待确认第 119、126 项）：哪些已注册的沙箱驱动提供给租户新建目标。默认提供全部已注册的驱动（包括只在替身上
    验证过的 `vercel`、`daytona`）；`hidden_drivers` 中的驱动不出现在 `listSandboxDrivers` 中，新建目标返回 `INVALID_ARGUMENT`
    （`details.reason=driver_not_offered`），已有目标与其上的实例照常工作（机器详情 `sandbox.driver_offered=false`）。
    `registered_drivers` 只读，是部署中注册的驱动。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxDriverSettings]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
