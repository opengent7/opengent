from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.runtime_verification_override import RuntimeVerificationOverride
from ...models.runtime_version import RuntimeVersion
from ...types import UNSET, Response, Unset


def _get_kwargs(
    runtime_version: str,
    *,
    body: RuntimeVerificationOverride,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/runtimes/{runtime_version}:set-default".format(runtime_version=runtime_version,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    if response.status_code == 200:
        response_200 = RuntimeVersion.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RuntimeVersion]]:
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
    body: RuntimeVerificationOverride,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVersion]]:
    """ 设为默认版本

     超级管理员。只有已发布且最新验证通过的版本可以设为默认；force=true 且 reason
    非空可绕过验证并审计。新实例使用默认版本。错误码：`PERMISSION_DENIED`（非超级管理员）、`NOT_FOUND`、`INVALID_STATE`（当前状态不允许）。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RuntimeVerificationOverride):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVersion]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
body=body,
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
    body: RuntimeVerificationOverride,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    """ 设为默认版本

     超级管理员。只有已发布且最新验证通过的版本可以设为默认；force=true 且 reason
    非空可绕过验证并审计。新实例使用默认版本。错误码：`PERMISSION_DENIED`（非超级管理员）、`NOT_FOUND`、`INVALID_STATE`（当前状态不允许）。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RuntimeVerificationOverride):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVersion]
     """


    return sync_detailed(
        runtime_version=runtime_version,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RuntimeVerificationOverride,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVersion]]:
    """ 设为默认版本

     超级管理员。只有已发布且最新验证通过的版本可以设为默认；force=true 且 reason
    非空可绕过验证并审计。新实例使用默认版本。错误码：`PERMISSION_DENIED`（非超级管理员）、`NOT_FOUND`、`INVALID_STATE`（当前状态不允许）。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RuntimeVerificationOverride):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVersion]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
body=body,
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
    body: RuntimeVerificationOverride,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    """ 设为默认版本

     超级管理员。只有已发布且最新验证通过的版本可以设为默认；force=true 且 reason
    非空可绕过验证并审计。新实例使用默认版本。错误码：`PERMISSION_DENIED`（非超级管理员）、`NOT_FOUND`、`INVALID_STATE`（当前状态不允许）。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RuntimeVerificationOverride):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVersion]
     """


    return (await asyncio_detailed(
        runtime_version=runtime_version,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
