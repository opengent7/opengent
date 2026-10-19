from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.lifecycle_policy import LifecyclePolicy
from ...models.lifecycle_policy_level import LifecyclePolicyLevel
from ...types import UNSET, Response


def _get_kwargs(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/lifecycle-policies/{level}/{scope_id}".format(level=level,scope_id=scope_id,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    if response.status_code == 200:
        response_200 = LifecyclePolicy.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    """ 某一层的策略

     返回该层保存的设置（没有保存时 `settings` 为空对象、不含 `id`）。可读范围：租户、执行目标、实例规格层为租户管理员；
    项目层为项目成员与管理员；实例层为实例所有者与管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicy]]
     """


    kwargs = _get_kwargs(
        level=level,
scope_id=scope_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    """ 某一层的策略

     返回该层保存的设置（没有保存时 `settings` 为空对象、不含 `id`）。可读范围：租户、执行目标、实例规格层为租户管理员；
    项目层为项目成员与管理员；实例层为实例所有者与管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicy]
     """


    return sync_detailed(
        level=level,
scope_id=scope_id,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    """ 某一层的策略

     返回该层保存的设置（没有保存时 `settings` 为空对象、不含 `id`）。可读范围：租户、执行目标、实例规格层为租户管理员；
    项目层为项目成员与管理员；实例层为实例所有者与管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicy]]
     """


    kwargs = _get_kwargs(
        level=level,
scope_id=scope_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    """ 某一层的策略

     返回该层保存的设置（没有保存时 `settings` 为空对象、不含 `id`）。可读范围：租户、执行目标、实例规格层为租户管理员；
    项目层为项目成员与管理员；实例层为实例所有者与管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicy]
     """


    return (await asyncio_detailed(
        level=level,
scope_id=scope_id,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
