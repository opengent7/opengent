from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.created_model_virtual_key import CreatedModelVirtualKey
from ...models.error_body import ErrorBody
from ...models.rotate_model_virtual_key_request import RotateModelVirtualKeyRequest
from ...types import UNSET, Response


def _get_kwargs(
    key: str,
    *,
    body: RotateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/me/model-keys/{key}:rotate".format(key=key,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CreatedModelVirtualKey.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    key: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RotateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 轮换模型 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为本人的一个未吊销的 Key 生成新的 secret（ID 不变），旧令牌在提交后立即失效；有效期按 `ttl_days` 重新计算（规则同签发）。
    与签发相同，要求策略开启、仍是项目成员且项目未归档，签发人范围与个人 API Token 的规则也相同。不属于本人或其他租户的 Key
    返回 `NOT_FOUND`；已吊销 `INVALID_STATE`。
    写审计 `rotateMyModelKey` 与 Key 事件 `rotate`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (RotateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedModelVirtualKey, ErrorBody]]
     """


    kwargs = _get_kwargs(
        key=key,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    key: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RotateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 轮换模型 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为本人的一个未吊销的 Key 生成新的 secret（ID 不变），旧令牌在提交后立即失效；有效期按 `ttl_days` 重新计算（规则同签发）。
    与签发相同，要求策略开启、仍是项目成员且项目未归档，签发人范围与个人 API Token 的规则也相同。不属于本人或其他租户的 Key
    返回 `NOT_FOUND`；已吊销 `INVALID_STATE`。
    写审计 `rotateMyModelKey` 与 Key 事件 `rotate`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (RotateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedModelVirtualKey, ErrorBody]
     """


    return sync_detailed(
        key=key,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    key: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RotateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 轮换模型 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为本人的一个未吊销的 Key 生成新的 secret（ID 不变），旧令牌在提交后立即失效；有效期按 `ttl_days` 重新计算（规则同签发）。
    与签发相同，要求策略开启、仍是项目成员且项目未归档，签发人范围与个人 API Token 的规则也相同。不属于本人或其他租户的 Key
    返回 `NOT_FOUND`；已吊销 `INVALID_STATE`。
    写审计 `rotateMyModelKey` 与 Key 事件 `rotate`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (RotateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedModelVirtualKey, ErrorBody]]
     """


    kwargs = _get_kwargs(
        key=key,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    key: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RotateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 轮换模型 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为本人的一个未吊销的 Key 生成新的 secret（ID 不变），旧令牌在提交后立即失效；有效期按 `ttl_days` 重新计算（规则同签发）。
    与签发相同，要求策略开启、仍是项目成员且项目未归档，签发人范围与个人 API Token 的规则也相同。不属于本人或其他租户的 Key
    返回 `NOT_FOUND`；已吊销 `INVALID_STATE`。
    写审计 `rotateMyModelKey` 与 Key 事件 `rotate`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (RotateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedModelVirtualKey, ErrorBody]
     """


    return (await asyncio_detailed(
        key=key,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
