from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_capability_list import InstanceCapabilityList
from ...models.set_instance_capabilities_request import SetInstanceCapabilitiesRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: SetInstanceCapabilitiesRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/instances/{instance}/capabilities".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    if response.status_code == 200:
        response_200 = InstanceCapabilityList.from_dict(response.json())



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
    body: SetInstanceCapabilitiesRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceCapabilityList]]:
    r""" 开关实例的 Skill、MCP 与插件

     实例所有者按条目开关（不受\"默认启用\"约束，管理员不能强制）；只能设置实例可见的条目；`enabled` 为空表示恢复为下发方式的默认值。
    运行中的实例在下次同步时生效（S2）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceCapabilitiesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceCapabilityList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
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
    body: SetInstanceCapabilitiesRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    r""" 开关实例的 Skill、MCP 与插件

     实例所有者按条目开关（不受\"默认启用\"约束，管理员不能强制）；只能设置实例可见的条目；`enabled` 为空表示恢复为下发方式的默认值。
    运行中的实例在下次同步时生效（S2）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceCapabilitiesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceCapabilityList]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetInstanceCapabilitiesRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceCapabilityList]]:
    r""" 开关实例的 Skill、MCP 与插件

     实例所有者按条目开关（不受\"默认启用\"约束，管理员不能强制）；只能设置实例可见的条目；`enabled` 为空表示恢复为下发方式的默认值。
    运行中的实例在下次同步时生效（S2）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceCapabilitiesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceCapabilityList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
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
    body: SetInstanceCapabilitiesRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceCapabilityList]]:
    r""" 开关实例的 Skill、MCP 与插件

     实例所有者按条目开关（不受\"默认启用\"约束，管理员不能强制）；只能设置实例可见的条目；`enabled` 为空表示恢复为下发方式的默认值。
    运行中的实例在下次同步时生效（S2）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceCapabilitiesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceCapabilityList]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
