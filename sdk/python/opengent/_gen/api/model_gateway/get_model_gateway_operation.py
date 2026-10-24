from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_operation import ModelGatewayOperation
from ...types import UNSET, Response


def _get_kwargs(
    operation: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/operations/{operation}".format(operation=operation,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    if response.status_code == 200:
        response_200 = ModelGatewayOperation.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
    """ 读取模型网关的异步操作

     租户管理员。读取托管轮换等操作的状态（Admin Web 在操作结束前轮询它）。不在本租户的操作为 `404`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i8.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayOperation]]
     """


    kwargs = _get_kwargs(
        operation=operation,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    """ 读取模型网关的异步操作

     租户管理员。读取托管轮换等操作的状态（Admin Web 在操作结束前轮询它）。不在本租户的操作为 `404`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i8.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayOperation]
     """


    return sync_detailed(
        operation=operation,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
    """ 读取模型网关的异步操作

     租户管理员。读取托管轮换等操作的状态（Admin Web 在操作结束前轮询它）。不在本租户的操作为 `404`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i8.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayOperation]]
     """


    kwargs = _get_kwargs(
        operation=operation,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    """ 读取模型网关的异步操作

     租户管理员。读取托管轮换等操作的状态（Admin Web 在操作结束前轮询它）。不在本租户的操作为 `404`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i8.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayOperation]
     """


    return (await asyncio_detailed(
        operation=operation,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
