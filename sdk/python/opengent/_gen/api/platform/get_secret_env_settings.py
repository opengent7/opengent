from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.secret_env_settings import SecretEnvSettings
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/secret-env-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    if response.status_code == 200:
        response_200 = SecretEnvSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    """ 密钥环境变量设置

     超级管理员：成员、项目与租户的 env 密钥可以使用的 `T3CODE_` 变量名（待确认第 46 项）。`T3CODE_` 前缀默认保留（这些变量能改变
    T3 自身的行为），这里只能从 `candidates` 中放行；`candidates` 是平台评估过、不涉及 T3 鉴权、监听地址、遥测与平台托管配置的
    变量名（目前只有 `T3CODE_CODEX_LAUNCH_ARGS`），平台下发的 `T3CODE_` 变量永远不能放行。默认不放行任何变量名。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretEnvSettings]]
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

) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    """ 密钥环境变量设置

     超级管理员：成员、项目与租户的 env 密钥可以使用的 `T3CODE_` 变量名（待确认第 46 项）。`T3CODE_` 前缀默认保留（这些变量能改变
    T3 自身的行为），这里只能从 `candidates` 中放行；`candidates` 是平台评估过、不涉及 T3 鉴权、监听地址、遥测与平台托管配置的
    变量名（目前只有 `T3CODE_CODEX_LAUNCH_ARGS`），平台下发的 `T3CODE_` 变量永远不能放行。默认不放行任何变量名。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretEnvSettings]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    """ 密钥环境变量设置

     超级管理员：成员、项目与租户的 env 密钥可以使用的 `T3CODE_` 变量名（待确认第 46 项）。`T3CODE_` 前缀默认保留（这些变量能改变
    T3 自身的行为），这里只能从 `candidates` 中放行；`candidates` 是平台评估过、不涉及 T3 鉴权、监听地址、遥测与平台托管配置的
    变量名（目前只有 `T3CODE_CODEX_LAUNCH_ARGS`），平台下发的 `T3CODE_` 变量永远不能放行。默认不放行任何变量名。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretEnvSettings]]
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

) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    """ 密钥环境变量设置

     超级管理员：成员、项目与租户的 env 密钥可以使用的 `T3CODE_` 变量名（待确认第 46 项）。`T3CODE_` 前缀默认保留（这些变量能改变
    T3 自身的行为），这里只能从 `candidates` 中放行；`candidates` 是平台评估过、不涉及 T3 鉴权、监听地址、遥测与平台托管配置的
    变量名（目前只有 `T3CODE_CODEX_LAUNCH_ARGS`），平台下发的 `T3CODE_` 变量永远不能放行。默认不放行任何变量名。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretEnvSettings]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
