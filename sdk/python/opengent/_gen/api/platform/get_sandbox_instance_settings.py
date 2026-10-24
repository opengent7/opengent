from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sandbox_instance_settings import SandboxInstanceSettings
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/sandbox-instance-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    if response.status_code == 200:
        response_200 = SandboxInstanceSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 沙箱实例设置

     超级管理员（D-084，确认事项 106、137）：沙箱单次运行上限前强制重启的通知范围与提前提醒、控制面启动时是否对已有沙箱
    重新下发 tunnel 方式的出站规则。默认值与开关出现之前的行为相同。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxInstanceSettings]]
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

) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 沙箱实例设置

     超级管理员（D-084，确认事项 106、137）：沙箱单次运行上限前强制重启的通知范围与提前提醒、控制面启动时是否对已有沙箱
    重新下发 tunnel 方式的出站规则。默认值与开关出现之前的行为相同。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxInstanceSettings]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 沙箱实例设置

     超级管理员（D-084，确认事项 106、137）：沙箱单次运行上限前强制重启的通知范围与提前提醒、控制面启动时是否对已有沙箱
    重新下发 tunnel 方式的出站规则。默认值与开关出现之前的行为相同。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxInstanceSettings]]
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

) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 沙箱实例设置

     超级管理员（D-084，确认事项 106、137）：沙箱单次运行上限前强制重启的通知范围与提前提醒、控制面启动时是否对已有沙箱
    重新下发 tunnel 方式的出站规则。默认值与开关出现之前的行为相同。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxInstanceSettings]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
