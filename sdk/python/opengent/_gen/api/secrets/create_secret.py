from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_secret_request import CreateSecretRequest
from ...models.error_body import ErrorBody
from ...models.secret import Secret
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/secrets",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Secret]]:
    if response.status_code == 201:
        response_201 = Secret.from_dict(response.json())



        return response_201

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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Secret]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Secret]]:
    """ 新建密钥

     `scope=tenant`：租户管理员，`allowed_project_ids` 为空表示全部项目可用；`scope=project`：租户管理员或该项目的项目管理员；
    `scope=user`：成员本人（只有本人可见、可绑定）。类型：`env` 注入为环境变量 `env_name`（同时写入密钥文件）；
    `file` 只写入实例内 tmpfs 的 `/run/opengent/secrets/{file_name}`；`api_key` 是模型供应商引用的租户级密钥，不能绑定到实例。
    值信封加密保存，只写不读，最大 64 KiB。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（同名）、
    `UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Secret]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Secret]]:
    """ 新建密钥

     `scope=tenant`：租户管理员，`allowed_project_ids` 为空表示全部项目可用；`scope=project`：租户管理员或该项目的项目管理员；
    `scope=user`：成员本人（只有本人可见、可绑定）。类型：`env` 注入为环境变量 `env_name`（同时写入密钥文件）；
    `file` 只写入实例内 tmpfs 的 `/run/opengent/secrets/{file_name}`；`api_key` 是模型供应商引用的租户级密钥，不能绑定到实例。
    值信封加密保存，只写不读，最大 64 KiB。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（同名）、
    `UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Secret]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Secret]]:
    """ 新建密钥

     `scope=tenant`：租户管理员，`allowed_project_ids` 为空表示全部项目可用；`scope=project`：租户管理员或该项目的项目管理员；
    `scope=user`：成员本人（只有本人可见、可绑定）。类型：`env` 注入为环境变量 `env_name`（同时写入密钥文件）；
    `file` 只写入实例内 tmpfs 的 `/run/opengent/secrets/{file_name}`；`api_key` 是模型供应商引用的租户级密钥，不能绑定到实例。
    值信封加密保存，只写不读，最大 64 KiB。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（同名）、
    `UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Secret]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Secret]]:
    """ 新建密钥

     `scope=tenant`：租户管理员，`allowed_project_ids` 为空表示全部项目可用；`scope=project`：租户管理员或该项目的项目管理员；
    `scope=user`：成员本人（只有本人可见、可绑定）。类型：`env` 注入为环境变量 `env_name`（同时写入密钥文件）；
    `file` 只写入实例内 tmpfs 的 `/run/opengent/secrets/{file_name}`；`api_key` 是模型供应商引用的租户级密钥，不能绑定到实例。
    值信封加密保存，只写不读，最大 64 KiB。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（同名）、
    `UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Secret]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
