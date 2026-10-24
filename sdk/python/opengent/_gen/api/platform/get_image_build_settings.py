from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.image_build_settings import ImageBuildSettings
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/image-build-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    if response.status_code == 200:
        response_200 = ImageBuildSettings.from_dict(response.json())



        return response_200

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

) -> Response[Union[ErrorBody, ImageBuildSettings]]:
    """ 镜像构建设置

     超级管理员：自定义镜像构建的平台设置（plan-custom-images.md 4.5、6.1），租户不能提高限额。扫描下限：`scan_min_block_severity`
    是租户阻断阈值的上限（租户只能设置相同或更严格的阈值，`NONE` 表示允许租户不阻断）；`scan_block_unfixed` 为 true 时所有租户都
    阻断没有修复版本的漏洞；`allow_scan_waiver` 为 false 时任何租户都不能豁免。总开关是部署配置 `image_build.enabled`。
    镜像开关（2026-10-24）：在线验证频率下限、租户能否在 Runtime 被拉黑时保留原版本及等待上限、超级管理员在租户视图中的
    权限、仓库令牌的逐次审计、构建服务开启后补发 K8s 凭据告警通知、节点侧镜像回收阈值；旧数据中没有的项取默认值。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ImageBuildSettings]]
     """


    kwargs = _get_kwargs(
        
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    """ 镜像构建设置

     超级管理员：自定义镜像构建的平台设置（plan-custom-images.md 4.5、6.1），租户不能提高限额。扫描下限：`scan_min_block_severity`
    是租户阻断阈值的上限（租户只能设置相同或更严格的阈值，`NONE` 表示允许租户不阻断）；`scan_block_unfixed` 为 true 时所有租户都
    阻断没有修复版本的漏洞；`allow_scan_waiver` 为 false 时任何租户都不能豁免。总开关是部署配置 `image_build.enabled`。
    镜像开关（2026-10-24）：在线验证频率下限、租户能否在 Runtime 被拉黑时保留原版本及等待上限、超级管理员在租户视图中的
    权限、仓库令牌的逐次审计、构建服务开启后补发 K8s 凭据告警通知、节点侧镜像回收阈值；旧数据中没有的项取默认值。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ImageBuildSettings]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, ImageBuildSettings]]:
    """ 镜像构建设置

     超级管理员：自定义镜像构建的平台设置（plan-custom-images.md 4.5、6.1），租户不能提高限额。扫描下限：`scan_min_block_severity`
    是租户阻断阈值的上限（租户只能设置相同或更严格的阈值，`NONE` 表示允许租户不阻断）；`scan_block_unfixed` 为 true 时所有租户都
    阻断没有修复版本的漏洞；`allow_scan_waiver` 为 false 时任何租户都不能豁免。总开关是部署配置 `image_build.enabled`。
    镜像开关（2026-10-24）：在线验证频率下限、租户能否在 Runtime 被拉黑时保留原版本及等待上限、超级管理员在租户视图中的
    权限、仓库令牌的逐次审计、构建服务开启后补发 K8s 凭据告警通知、节点侧镜像回收阈值；旧数据中没有的项取默认值。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ImageBuildSettings]]
     """


    kwargs = _get_kwargs(
        
    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ImageBuildSettings]]:
    """ 镜像构建设置

     超级管理员：自定义镜像构建的平台设置（plan-custom-images.md 4.5、6.1），租户不能提高限额。扫描下限：`scan_min_block_severity`
    是租户阻断阈值的上限（租户只能设置相同或更严格的阈值，`NONE` 表示允许租户不阻断）；`scan_block_unfixed` 为 true 时所有租户都
    阻断没有修复版本的漏洞；`allow_scan_waiver` 为 false 时任何租户都不能豁免。总开关是部署配置 `image_build.enabled`。
    镜像开关（2026-10-24）：在线验证频率下限、租户能否在 Runtime 被拉黑时保留原版本及等待上限、超级管理员在租户视图中的
    权限、仓库令牌的逐次审计、构建服务开启后补发 K8s 凭据告警通知、节点侧镜像回收阈值；旧数据中没有的项取默认值。
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ImageBuildSettings]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
