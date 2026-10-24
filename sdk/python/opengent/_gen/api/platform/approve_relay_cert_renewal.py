from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.relay_cert_renewal import RelayCertRenewal
from ...types import UNSET, Response, Unset


def _get_kwargs(
    renewal: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/platform/relay-cert-renewals/{renewal}:approve".format(renewal=renewal,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RelayCertRenewal]]:
    if response.status_code == 200:
        response_200 = RelayCertRenewal.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RelayCertRenewal]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    renewal: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RelayCertRenewal]]:
    """ 批准中继证书续期

     超级管理员，写审计 `approveRelayCertRenewal`。中继下一次请求续期时（每小时，或连接器重连时）由 Gateway 签发，签发后申请变为
    `issued`。只能批准 `pending` 的申请（否则 `INVALID_STATE`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`。

    Args:
        renewal (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelayCertRenewal]]
     """


    kwargs = _get_kwargs(
        renewal=renewal,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    renewal: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RelayCertRenewal]]:
    """ 批准中继证书续期

     超级管理员，写审计 `approveRelayCertRenewal`。中继下一次请求续期时（每小时，或连接器重连时）由 Gateway 签发，签发后申请变为
    `issued`。只能批准 `pending` 的申请（否则 `INVALID_STATE`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`。

    Args:
        renewal (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelayCertRenewal]
     """


    return sync_detailed(
        renewal=renewal,
client=client,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    renewal: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RelayCertRenewal]]:
    """ 批准中继证书续期

     超级管理员，写审计 `approveRelayCertRenewal`。中继下一次请求续期时（每小时，或连接器重连时）由 Gateway 签发，签发后申请变为
    `issued`。只能批准 `pending` 的申请（否则 `INVALID_STATE`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`。

    Args:
        renewal (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelayCertRenewal]]
     """


    kwargs = _get_kwargs(
        renewal=renewal,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    renewal: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RelayCertRenewal]]:
    """ 批准中继证书续期

     超级管理员，写审计 `approveRelayCertRenewal`。中继下一次请求续期时（每小时，或连接器重连时）由 Gateway 签发，签发后申请变为
    `issued`。只能批准 `pending` 的申请（否则 `INVALID_STATE`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`。

    Args:
        renewal (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelayCertRenewal]
     """


    return (await asyncio_detailed(
        renewal=renewal,
client=client,
idempotency_key=idempotency_key,

    )).parsed
