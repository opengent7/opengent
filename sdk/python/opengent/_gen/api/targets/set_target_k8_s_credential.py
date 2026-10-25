from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.k8s_credential import K8SCredential
from ...models.k8s_credential_input import K8SCredentialInput
from ...types import UNSET, Response, Unset


def _get_kwargs(
    target: str,
    *,
    body: K8SCredentialInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/targets/{target}/k8s-credential".format(target=target,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, K8SCredential]]:
    if response.status_code == 200:
        response_200 = K8SCredential.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, K8SCredential]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: K8SCredentialInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, K8SCredential]]:
    """ 填写或更换 K8s API 直连凭据

     租户管理员。目标必须是 `access_mode=api` 的 `kubernetes` 目标。凭据为 kubeconfig（取当前上下文，只接受内嵌的
    ServiceAccount Token 与 CA，不接受 exec 插件与本机文件）或 API Server 地址 + CA + Token；以主密钥信封加密保存，只写不读。
    跳过 TLS 校验只在平台以开发模式运行时允许，否则返回 `INVALID_ARGUMENT`（`details.field=insecure_skip_tls_verify`）。
    保存时立即校验：连通性、版本、逐项权限（缺少的权限列在 `check.missing`）、StorageClass 与 RuntimeClass。首次保存时校验未
    通过也会保存，以便管理员补齐权限后重新校验；更换当前健康的凭据（在线轮换）时新凭据必须通过校验，否则返回
    `INVALID_ARGUMENT`（`details.field=credential`，`details.check` 为新凭据的校验结果），继续使用原凭据。
    平台每 2 分钟重新校验已保存的凭据；失效时机器显示 `not_ready`、不再调度新实例，并通知租户管理员，已运行的实例不受影响。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（API Server
    指向云元数据或链路本地地址）、`INVALID_STATE`（不是 API 直连的 K8s 目标）、`UNAVAILABLE`（未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (K8SCredentialInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, K8SCredential]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: K8SCredentialInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, K8SCredential]]:
    """ 填写或更换 K8s API 直连凭据

     租户管理员。目标必须是 `access_mode=api` 的 `kubernetes` 目标。凭据为 kubeconfig（取当前上下文，只接受内嵌的
    ServiceAccount Token 与 CA，不接受 exec 插件与本机文件）或 API Server 地址 + CA + Token；以主密钥信封加密保存，只写不读。
    跳过 TLS 校验只在平台以开发模式运行时允许，否则返回 `INVALID_ARGUMENT`（`details.field=insecure_skip_tls_verify`）。
    保存时立即校验：连通性、版本、逐项权限（缺少的权限列在 `check.missing`）、StorageClass 与 RuntimeClass。首次保存时校验未
    通过也会保存，以便管理员补齐权限后重新校验；更换当前健康的凭据（在线轮换）时新凭据必须通过校验，否则返回
    `INVALID_ARGUMENT`（`details.field=credential`，`details.check` 为新凭据的校验结果），继续使用原凭据。
    平台每 2 分钟重新校验已保存的凭据；失效时机器显示 `not_ready`、不再调度新实例，并通知租户管理员，已运行的实例不受影响。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（API Server
    指向云元数据或链路本地地址）、`INVALID_STATE`（不是 API 直连的 K8s 目标）、`UNAVAILABLE`（未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (K8SCredentialInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, K8SCredential]
     """


    return sync_detailed(
        target=target,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: K8SCredentialInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, K8SCredential]]:
    """ 填写或更换 K8s API 直连凭据

     租户管理员。目标必须是 `access_mode=api` 的 `kubernetes` 目标。凭据为 kubeconfig（取当前上下文，只接受内嵌的
    ServiceAccount Token 与 CA，不接受 exec 插件与本机文件）或 API Server 地址 + CA + Token；以主密钥信封加密保存，只写不读。
    跳过 TLS 校验只在平台以开发模式运行时允许，否则返回 `INVALID_ARGUMENT`（`details.field=insecure_skip_tls_verify`）。
    保存时立即校验：连通性、版本、逐项权限（缺少的权限列在 `check.missing`）、StorageClass 与 RuntimeClass。首次保存时校验未
    通过也会保存，以便管理员补齐权限后重新校验；更换当前健康的凭据（在线轮换）时新凭据必须通过校验，否则返回
    `INVALID_ARGUMENT`（`details.field=credential`，`details.check` 为新凭据的校验结果），继续使用原凭据。
    平台每 2 分钟重新校验已保存的凭据；失效时机器显示 `not_ready`、不再调度新实例，并通知租户管理员，已运行的实例不受影响。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（API Server
    指向云元数据或链路本地地址）、`INVALID_STATE`（不是 API 直连的 K8s 目标）、`UNAVAILABLE`（未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (K8SCredentialInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, K8SCredential]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: K8SCredentialInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, K8SCredential]]:
    """ 填写或更换 K8s API 直连凭据

     租户管理员。目标必须是 `access_mode=api` 的 `kubernetes` 目标。凭据为 kubeconfig（取当前上下文，只接受内嵌的
    ServiceAccount Token 与 CA，不接受 exec 插件与本机文件）或 API Server 地址 + CA + Token；以主密钥信封加密保存，只写不读。
    跳过 TLS 校验只在平台以开发模式运行时允许，否则返回 `INVALID_ARGUMENT`（`details.field=insecure_skip_tls_verify`）。
    保存时立即校验：连通性、版本、逐项权限（缺少的权限列在 `check.missing`）、StorageClass 与 RuntimeClass。首次保存时校验未
    通过也会保存，以便管理员补齐权限后重新校验；更换当前健康的凭据（在线轮换）时新凭据必须通过校验，否则返回
    `INVALID_ARGUMENT`（`details.field=credential`，`details.check` 为新凭据的校验结果），继续使用原凭据。
    平台每 2 分钟重新校验已保存的凭据；失效时机器显示 `not_ready`、不再调度新实例，并通知租户管理员，已运行的实例不受影响。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（API Server
    指向云元数据或链路本地地址）、`INVALID_STATE`（不是 API 直连的 K8s 目标）、`UNAVAILABLE`（未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (K8SCredentialInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, K8SCredential]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
