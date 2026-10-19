from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.lifecycle_policy_level import LifecyclePolicyLevel
from ...models.lifecycle_policy_list import LifecyclePolicyList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    level: Union[Unset, LifecyclePolicyLevel] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_level: Union[Unset, str] = UNSET
    if not isinstance(level, Unset):
        json_level = level.value

    params["level"] = json_level


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/lifecycle-policies",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LifecyclePolicyList]]:
    if response.status_code == 200:
        response_200 = LifecyclePolicyList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LifecyclePolicyList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    level: Union[Unset, LifecyclePolicyLevel] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicyList]]:
    """ 生命周期策略列表

     租户管理员查看本租户各层级保存的策略（需求文档 §10.2.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        level (Union[Unset, LifecyclePolicyLevel]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicyList]]
     """


    kwargs = _get_kwargs(
        level=level,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    level: Union[Unset, LifecyclePolicyLevel] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicyList]]:
    """ 生命周期策略列表

     租户管理员查看本租户各层级保存的策略（需求文档 §10.2.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        level (Union[Unset, LifecyclePolicyLevel]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicyList]
     """


    return sync_detailed(
        client=client,
level=level,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    level: Union[Unset, LifecyclePolicyLevel] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicyList]]:
    """ 生命周期策略列表

     租户管理员查看本租户各层级保存的策略（需求文档 §10.2.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        level (Union[Unset, LifecyclePolicyLevel]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicyList]]
     """


    kwargs = _get_kwargs(
        level=level,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    level: Union[Unset, LifecyclePolicyLevel] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicyList]]:
    """ 生命周期策略列表

     租户管理员查看本租户各层级保存的策略（需求文档 §10.2.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        level (Union[Unset, LifecyclePolicyLevel]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicyList]
     """


    return (await asyncio_detailed(
        client=client,
level=level,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
