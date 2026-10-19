from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_secrets_scope import ListSecretsScope
from ...models.secret_list import SecretList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    scope: Union[Unset, ListSecretsScope] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_scope: Union[Unset, str] = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/secrets",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SecretList]]:
    if response.status_code == 200:
        response_200 = SecretList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SecretList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, ListSecretsScope] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SecretList]]:
    """ 密钥列表

     只返回元数据与末 4 位，不返回明文或密文（需求文档 §6.5）。可见范围：租户管理员看到租户级与全部项目级密钥；
    项目管理员与成员看到自己所在项目可用的租户级密钥（`api_key` 类型除外）与这些项目的项目级密钥；成员级密钥只有本人可见。
    可按 `scope`、`project_id`（该项目可用的密钥）筛选。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, ListSecretsScope]):
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretList]]
     """


    kwargs = _get_kwargs(
        scope=scope,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, ListSecretsScope] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SecretList]]:
    """ 密钥列表

     只返回元数据与末 4 位，不返回明文或密文（需求文档 §6.5）。可见范围：租户管理员看到租户级与全部项目级密钥；
    项目管理员与成员看到自己所在项目可用的租户级密钥（`api_key` 类型除外）与这些项目的项目级密钥；成员级密钥只有本人可见。
    可按 `scope`、`project_id`（该项目可用的密钥）筛选。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, ListSecretsScope]):
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretList]
     """


    return sync_detailed(
        client=client,
scope=scope,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, ListSecretsScope] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SecretList]]:
    """ 密钥列表

     只返回元数据与末 4 位，不返回明文或密文（需求文档 §6.5）。可见范围：租户管理员看到租户级与全部项目级密钥；
    项目管理员与成员看到自己所在项目可用的租户级密钥（`api_key` 类型除外）与这些项目的项目级密钥；成员级密钥只有本人可见。
    可按 `scope`、`project_id`（该项目可用的密钥）筛选。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, ListSecretsScope]):
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretList]]
     """


    kwargs = _get_kwargs(
        scope=scope,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, ListSecretsScope] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SecretList]]:
    """ 密钥列表

     只返回元数据与末 4 位，不返回明文或密文（需求文档 §6.5）。可见范围：租户管理员看到租户级与全部项目级密钥；
    项目管理员与成员看到自己所在项目可用的租户级密钥（`api_key` 类型除外）与这些项目的项目级密钥；成员级密钥只有本人可见。
    可按 `scope`、`project_id`（该项目可用的密钥）筛选。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, ListSecretsScope]):
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretList]
     """


    return (await asyncio_detailed(
        client=client,
scope=scope,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
