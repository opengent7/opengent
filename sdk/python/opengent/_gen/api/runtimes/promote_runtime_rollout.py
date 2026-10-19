from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.promote_runtime_rollout_request import PromoteRuntimeRolloutRequest
from ...models.runtime_rollout import RuntimeRollout
from ...types import UNSET, Response, Unset


def _get_kwargs(
    rollout: str,
    *,
    body: PromoteRuntimeRolloutRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/runtime-rollouts/{rollout}:promote".format(rollout=rollout,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RuntimeRollout]]:
    if response.status_code == 200:
        response_200 = RuntimeRollout.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RuntimeRollout]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    rollout: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PromoteRuntimeRolloutRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeRollout]]:
    """ 扩大灰度比例 Runtime 发布计划

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`INVALID_ARGUMENT`。

    Args:
        rollout (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PromoteRuntimeRolloutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeRollout]]
     """


    kwargs = _get_kwargs(
        rollout=rollout,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    rollout: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PromoteRuntimeRolloutRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeRollout]]:
    """ 扩大灰度比例 Runtime 发布计划

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`INVALID_ARGUMENT`。

    Args:
        rollout (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PromoteRuntimeRolloutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeRollout]
     """


    return sync_detailed(
        rollout=rollout,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    rollout: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PromoteRuntimeRolloutRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeRollout]]:
    """ 扩大灰度比例 Runtime 发布计划

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`INVALID_ARGUMENT`。

    Args:
        rollout (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PromoteRuntimeRolloutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeRollout]]
     """


    kwargs = _get_kwargs(
        rollout=rollout,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    rollout: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PromoteRuntimeRolloutRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeRollout]]:
    """ 扩大灰度比例 Runtime 发布计划

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`INVALID_ARGUMENT`。

    Args:
        rollout (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PromoteRuntimeRolloutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeRollout]
     """


    return (await asyncio_detailed(
        rollout=rollout,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
