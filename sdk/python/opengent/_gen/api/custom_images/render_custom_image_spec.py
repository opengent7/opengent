from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.render_custom_image_spec_request import RenderCustomImageSpecRequest
from ...models.render_custom_image_spec_result import RenderCustomImageSpecResult
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: RenderCustomImageSpecRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-images:render",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RenderCustomImageSpecResult]]:
    if response.status_code == 200:
        response_200 = RenderCustomImageSpecResult.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RenderCustomImageSpecResult]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RenderCustomImageSpecRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RenderCustomImageSpecResult]]:
    """ 校验并预览规范

     校验结构化规范并返回渲染出的 Dockerfile 与环境变量脚本（不保存，供编辑界面实时预览）。规范有违规时 `valid` 为 false、
    `violations` 列出每一处违规、`dockerfile` 为空。只有租户管理员与项目管理员可以调用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RenderCustomImageSpecRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RenderCustomImageSpecResult]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RenderCustomImageSpecRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RenderCustomImageSpecResult]]:
    """ 校验并预览规范

     校验结构化规范并返回渲染出的 Dockerfile 与环境变量脚本（不保存，供编辑界面实时预览）。规范有违规时 `valid` 为 false、
    `violations` 列出每一处违规、`dockerfile` 为空。只有租户管理员与项目管理员可以调用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RenderCustomImageSpecRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RenderCustomImageSpecResult]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RenderCustomImageSpecRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RenderCustomImageSpecResult]]:
    """ 校验并预览规范

     校验结构化规范并返回渲染出的 Dockerfile 与环境变量脚本（不保存，供编辑界面实时预览）。规范有违规时 `valid` 为 false、
    `violations` 列出每一处违规、`dockerfile` 为空。只有租户管理员与项目管理员可以调用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RenderCustomImageSpecRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RenderCustomImageSpecResult]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RenderCustomImageSpecRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RenderCustomImageSpecResult]]:
    """ 校验并预览规范

     校验结构化规范并返回渲染出的 Dockerfile 与环境变量脚本（不保存，供编辑界面实时预览）。规范有违规时 `valid` 为 false、
    `violations` 列出每一处违规、`dockerfile` 为空。只有租户管理员与项目管理员可以调用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RenderCustomImageSpecRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RenderCustomImageSpecResult]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
