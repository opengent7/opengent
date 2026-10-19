from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.runtime_verification import RuntimeVerification
from ...types import UNSET, Response, Unset


def _get_kwargs(
    runtime_version: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/runtimes/{runtime_version}:verify".format(runtime_version=runtime_version,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RuntimeVerification]]:
    if response.status_code == 202:
        response_202 = RuntimeVerification.from_dict(response.json())



        return response_202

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RuntimeVerification]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVerification]]:
    """ 自动验证 Runtime 及镜像中的 Agent

     超级管理员。在系统设置指定的项目创建候选版本实例并自检。错误码：`INVALID_STATE`（未配置验证项目或版本已拉黑）、`CONFLICT`（已有进行中的验证）、`NOT_FOUND`、`PER
    MISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVerification]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVerification]]:
    """ 自动验证 Runtime 及镜像中的 Agent

     超级管理员。在系统设置指定的项目创建候选版本实例并自检。错误码：`INVALID_STATE`（未配置验证项目或版本已拉黑）、`CONFLICT`（已有进行中的验证）、`NOT_FOUND`、`PER
    MISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVerification]
     """


    return sync_detailed(
        runtime_version=runtime_version,
client=client,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVerification]]:
    """ 自动验证 Runtime 及镜像中的 Agent

     超级管理员。在系统设置指定的项目创建候选版本实例并自检。错误码：`INVALID_STATE`（未配置验证项目或版本已拉黑）、`CONFLICT`（已有进行中的验证）、`NOT_FOUND`、`PER
    MISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVerification]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVerification]]:
    """ 自动验证 Runtime 及镜像中的 Agent

     超级管理员。在系统设置指定的项目创建候选版本实例并自检。错误码：`INVALID_STATE`（未配置验证项目或版本已拉黑）、`CONFLICT`（已有进行中的验证）、`NOT_FOUND`、`PER
    MISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVerification]
     """


    return (await asyncio_detailed(
        runtime_version=runtime_version,
client=client,
idempotency_key=idempotency_key,

    )).parsed
