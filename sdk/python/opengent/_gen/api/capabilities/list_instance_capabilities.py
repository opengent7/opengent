from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_capability_list import InstanceCapabilityList
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances/{instance}/capabilities".format(instance=instance,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    if response.status_code == 200:
        response_200 = InstanceCapabilityList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceCapabilityList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceCapabilityList]]:
    """ 实例的 Skill、MCP 与插件

     实例所有者。返回实例可见的全部条目（被项目停用、停用、拉黑或没有发布版本的不在其中）、来源、生效的下发方式与是否启用：
    成员设置过的以成员为准，否则 `default` 启用、`optional` 不启用。`managed_only` 表示实例是否只保留平台托管条目
    （与同步计划同一规则）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceCapabilityList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    """ 实例的 Skill、MCP 与插件

     实例所有者。返回实例可见的全部条目（被项目停用、停用、拉黑或没有发布版本的不在其中）、来源、生效的下发方式与是否启用：
    成员设置过的以成员为准，否则 `default` 启用、`optional` 不启用。`managed_only` 表示实例是否只保留平台托管条目
    （与同步计划同一规则）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceCapabilityList]
     """


    return sync_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceCapabilityList]]:
    """ 实例的 Skill、MCP 与插件

     实例所有者。返回实例可见的全部条目（被项目停用、停用、拉黑或没有发布版本的不在其中）、来源、生效的下发方式与是否启用：
    成员设置过的以成员为准，否则 `default` 启用、`optional` 不启用。`managed_only` 表示实例是否只保留平台托管条目
    （与同步计划同一规则）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceCapabilityList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    """ 实例的 Skill、MCP 与插件

     实例所有者。返回实例可见的全部条目（被项目停用、停用、拉黑或没有发布版本的不在其中）、来源、生效的下发方式与是否启用：
    成员设置过的以成员为准，否则 `default` 启用、`optional` 不启用。`managed_only` 表示实例是否只保留平台托管条目
    （与同步计划同一规则）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceCapabilityList]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
