from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sso_config import SSOConfig
from ...models.sso_config_input import SSOConfigInput
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: SSOConfigInput,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/tenants/{tenant}/sso".format(tenant=tenant,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SSOConfig]]:
    if response.status_code == 200:
        response_200 = SSOConfig.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SSOConfig]]:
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
    body: SSOConfigInput,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SSOConfig]]:
    """ 保存租户 OIDC 配置

     租户管理员。`client_secret` 只写不读，首次配置必填，之后省略表示不修改；信封加密存储。
    组声明按 `role_mappings` 顺序取第一条匹配的角色，都不匹配时使用 `default_role`，为空则拒绝登录。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（issuer
    指向云元数据或链路本地地址）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSOConfigInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSOConfig]]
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
    body: SSOConfigInput,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SSOConfig]]:
    """ 保存租户 OIDC 配置

     租户管理员。`client_secret` 只写不读，首次配置必填，之后省略表示不修改；信封加密存储。
    组声明按 `role_mappings` 顺序取第一条匹配的角色，都不匹配时使用 `default_role`，为空则拒绝登录。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（issuer
    指向云元数据或链路本地地址）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSOConfigInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSOConfig]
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
    body: SSOConfigInput,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SSOConfig]]:
    """ 保存租户 OIDC 配置

     租户管理员。`client_secret` 只写不读，首次配置必填，之后省略表示不修改；信封加密存储。
    组声明按 `role_mappings` 顺序取第一条匹配的角色，都不匹配时使用 `default_role`，为空则拒绝登录。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（issuer
    指向云元数据或链路本地地址）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSOConfigInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSOConfig]]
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
    body: SSOConfigInput,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SSOConfig]]:
    """ 保存租户 OIDC 配置

     租户管理员。`client_secret` 只写不读，首次配置必填，之后省略表示不修改；信封加密存储。
    组声明按 `role_mappings` 顺序取第一条匹配的角色，都不匹配时使用 `default_role`，为空则拒绝登录。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（issuer
    指向云元数据或链路本地地址）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSOConfigInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSOConfig]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
