from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.brand_asset import BrandAsset
from ...models.brand_asset_upload import BrandAssetUpload
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: BrandAssetUpload,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/tenants/{tenant}/brand-assets".format(tenant=tenant,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[BrandAsset, ErrorBody]]:
    if response.status_code == 201:
        response_201 = BrandAsset.from_dict(response.json())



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

    if response.status_code == 413:
        response_413 = ErrorBody.from_dict(response.json())



        return response_413

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[BrandAsset, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BrandAssetUpload,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[BrandAsset, ErrorBody]]:
    """ 上传租户品牌素材

     租户管理员上传 Logo 等品牌图片（PNG、JPEG、WebP，不超过 256 KiB；不接受 SVG）。素材公开可读
    （`GET /brand-assets/{asset}`），不要上传敏感内容。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (BrandAssetUpload):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BrandAsset, ErrorBody]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BrandAssetUpload,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[BrandAsset, ErrorBody]]:
    """ 上传租户品牌素材

     租户管理员上传 Logo 等品牌图片（PNG、JPEG、WebP，不超过 256 KiB；不接受 SVG）。素材公开可读
    （`GET /brand-assets/{asset}`），不要上传敏感内容。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (BrandAssetUpload):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BrandAsset, ErrorBody]
     """


    return sync_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BrandAssetUpload,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[BrandAsset, ErrorBody]]:
    """ 上传租户品牌素材

     租户管理员上传 Logo 等品牌图片（PNG、JPEG、WebP，不超过 256 KiB；不接受 SVG）。素材公开可读
    （`GET /brand-assets/{asset}`），不要上传敏感内容。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (BrandAssetUpload):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BrandAsset, ErrorBody]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BrandAssetUpload,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[BrandAsset, ErrorBody]]:
    """ 上传租户品牌素材

     租户管理员上传 Logo 等品牌图片（PNG、JPEG、WebP，不超过 256 KiB；不接受 SVG）。素材公开可读
    （`GET /brand-assets/{asset}`），不要上传敏感内容。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (BrandAssetUpload):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BrandAsset, ErrorBody]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
