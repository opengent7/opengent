from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_revision import CustomImageRevision
from ...models.error_body import ErrorBody
from ...models.reject_custom_image_revision_request import (
    RejectCustomImageRevisionRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    custom_image: str,
    revision: int,
    *,
    body: RejectCustomImageRevisionRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-images/{custom_image}/revisions/{revision}:reject".format(custom_image=custom_image,revision=revision,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageRevision, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageRevision.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageRevision, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    custom_image: str,
    revision: int,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RejectCustomImageRevisionRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageRevision, ErrorBody]]:
    """ 驳回修订

     租户管理员驳回项目自用镜像的待审批修订，必须填写原因（1–500 字符）；驳回的修订不能构建与发布，作者需要提交新修订。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        revision (int):  Example: 1.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (RejectCustomImageRevisionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageRevision, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
revision=revision,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    custom_image: str,
    revision: int,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RejectCustomImageRevisionRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageRevision, ErrorBody]]:
    """ 驳回修订

     租户管理员驳回项目自用镜像的待审批修订，必须填写原因（1–500 字符）；驳回的修订不能构建与发布，作者需要提交新修订。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        revision (int):  Example: 1.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (RejectCustomImageRevisionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageRevision, ErrorBody]
     """


    return sync_detailed(
        custom_image=custom_image,
revision=revision,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    custom_image: str,
    revision: int,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RejectCustomImageRevisionRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageRevision, ErrorBody]]:
    """ 驳回修订

     租户管理员驳回项目自用镜像的待审批修订，必须填写原因（1–500 字符）；驳回的修订不能构建与发布，作者需要提交新修订。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        revision (int):  Example: 1.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (RejectCustomImageRevisionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageRevision, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
revision=revision,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    custom_image: str,
    revision: int,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RejectCustomImageRevisionRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageRevision, ErrorBody]]:
    """ 驳回修订

     租户管理员驳回项目自用镜像的待审批修订，必须填写原因（1–500 字符）；驳回的修订不能构建与发布，作者需要提交新修订。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        revision (int):  Example: 1.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (RejectCustomImageRevisionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageRevision, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
revision=revision,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
