from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_virtual_key import ModelVirtualKey
from ...types import UNSET, Response, Unset


def _get_kwargs(
    key: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/me/model-keys/{key}:revoke".format(key=key,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelVirtualKey]]:
    if response.status_code == 200:
        response_200 = ModelVirtualKey.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelVirtualKey]]:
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelVirtualKey]]:
    """ 吊销模型 API Key

     吊销本人的一个 Key，提交后网关的下一个请求即拒绝（已开始的流不切断）。幂等：已吊销时返回当前状态。不属于本人或其他租户的
    Key 返回 `NOT_FOUND`。策略关闭时也可以吊销；签发人范围不限制吊销。个人 API Token 的规则与签发相同。写审计 `revokeMyModelKey`
    （参数带 `changed`）与 Key 事件 `revoke`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelVirtualKey]]
     """


    kwargs = _get_kwargs(
        key=key,
idempotency_key=idempotency_key,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelVirtualKey]]:
    """ 吊销模型 API Key

     吊销本人的一个 Key，提交后网关的下一个请求即拒绝（已开始的流不切断）。幂等：已吊销时返回当前状态。不属于本人或其他租户的
    Key 返回 `NOT_FOUND`。策略关闭时也可以吊销；签发人范围不限制吊销。个人 API Token 的规则与签发相同。写审计 `revokeMyModelKey`
    （参数带 `changed`）与 Key 事件 `revoke`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelVirtualKey]
     """


    return sync_detailed(
        key=key,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    key: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelVirtualKey]]:
    """ 吊销模型 API Key

     吊销本人的一个 Key，提交后网关的下一个请求即拒绝（已开始的流不切断）。幂等：已吊销时返回当前状态。不属于本人或其他租户的
    Key 返回 `NOT_FOUND`。策略关闭时也可以吊销；签发人范围不限制吊销。个人 API Token 的规则与签发相同。写审计 `revokeMyModelKey`
    （参数带 `changed`）与 Key 事件 `revoke`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelVirtualKey]]
     """


    kwargs = _get_kwargs(
        key=key,
idempotency_key=idempotency_key,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelVirtualKey]]:
    """ 吊销模型 API Key

     吊销本人的一个 Key，提交后网关的下一个请求即拒绝（已开始的流不切断）。幂等：已吊销时返回当前状态。不属于本人或其他租户的
    Key 返回 `NOT_FOUND`。策略关闭时也可以吊销；签发人范围不限制吊销。个人 API Token 的规则与签发相同。写审计 `revokeMyModelKey`
    （参数带 `changed`）与 Key 事件 `revoke`。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        key (str):  Example: mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelVirtualKey]
     """


    return (await asyncio_detailed(
        key=key,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
