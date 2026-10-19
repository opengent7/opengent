from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_signup_requests_response_200 import ListSignupRequestsResponse200
from ...models.list_signup_requests_status import ListSignupRequestsStatus
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    status: Union[Unset, ListSignupRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/signup-requests",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListSignupRequestsResponse200]]:
    if response.status_code == 200:
        response_200 = ListSignupRequestsResponse200.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListSignupRequestsResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, ListSignupRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ListSignupRequestsResponse200]]:
    """ 注册申请列表

     超级管理员。按创建时间倒序。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, ListSignupRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListSignupRequestsResponse200]]
     """


    kwargs = _get_kwargs(
        status=status,
page_size=page_size,
page_token=page_token,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, ListSignupRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ListSignupRequestsResponse200]]:
    """ 注册申请列表

     超级管理员。按创建时间倒序。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, ListSignupRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListSignupRequestsResponse200]
     """


    return sync_detailed(
        client=client,
status=status,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, ListSignupRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ListSignupRequestsResponse200]]:
    """ 注册申请列表

     超级管理员。按创建时间倒序。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, ListSignupRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListSignupRequestsResponse200]]
     """


    kwargs = _get_kwargs(
        status=status,
page_size=page_size,
page_token=page_token,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, ListSignupRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ListSignupRequestsResponse200]]:
    """ 注册申请列表

     超级管理员。按创建时间倒序。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, ListSignupRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListSignupRequestsResponse200]
     """


    return (await asyncio_detailed(
        client=client,
status=status,
page_size=page_size,
page_token=page_token,

    )).parsed
