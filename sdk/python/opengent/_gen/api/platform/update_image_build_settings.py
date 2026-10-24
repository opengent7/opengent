from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.image_build_settings import ImageBuildSettings
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: ImageBuildSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/platform/image-build-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    if response.status_code == 200:
        response_200 = ImageBuildSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ImageBuildSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: ImageBuildSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ImageBuildSettings]]:
    """ 修改镜像构建设置

     超级管理员，整体替换；限额必须为正，整次构建不短于构建步骤。镜像开关（`verification_min_mode` 到 `node_image_gc`）可以省略，
    省略的项保持当前值。修改写审计；节点回收阈值在 30 秒内下发到在线的 Docker / SSH 节点。下限提高后，已保存的租户策略中
    更宽松的项在执行时按下限处理。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ImageBuildSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ImageBuildSettings]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: ImageBuildSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    """ 修改镜像构建设置

     超级管理员，整体替换；限额必须为正，整次构建不短于构建步骤。镜像开关（`verification_min_mode` 到 `node_image_gc`）可以省略，
    省略的项保持当前值。修改写审计；节点回收阈值在 30 秒内下发到在线的 Docker / SSH 节点。下限提高后，已保存的租户策略中
    更宽松的项在执行时按下限处理。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ImageBuildSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ImageBuildSettings]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: ImageBuildSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ImageBuildSettings]]:
    """ 修改镜像构建设置

     超级管理员，整体替换；限额必须为正，整次构建不短于构建步骤。镜像开关（`verification_min_mode` 到 `node_image_gc`）可以省略，
    省略的项保持当前值。修改写审计；节点回收阈值在 30 秒内下发到在线的 Docker / SSH 节点。下限提高后，已保存的租户策略中
    更宽松的项在执行时按下限处理。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ImageBuildSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ImageBuildSettings]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: ImageBuildSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    """ 修改镜像构建设置

     超级管理员，整体替换；限额必须为正，整次构建不短于构建步骤。镜像开关（`verification_min_mode` 到 `node_image_gc`）可以省略，
    省略的项保持当前值。修改写审计；节点回收阈值在 30 秒内下发到在线的 Docker / SSH 节点。下限提高后，已保存的租户策略中
    更宽松的项在执行时按下限处理。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ImageBuildSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ImageBuildSettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
