from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_preset_list import EgressPresetList
from ...models.error_body import ErrorBody
from ...models.set_egress_preset_body import SetEgressPresetBody
from ...models.set_egress_preset_preset import SetEgressPresetPreset
from ...types import UNSET, Response, Unset


def _get_kwargs(
    preset: SetEgressPresetPreset,
    *,
    body: SetEgressPresetBody,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/egress-presets/{preset}".format(preset=preset,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressPresetList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressPresetList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressPresetList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    preset: SetEgressPresetPreset,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetEgressPresetBody,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressPresetList, ErrorBody]]:
    """ 启用或停用内置预设

     租户管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        preset (SetEgressPresetPreset):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetEgressPresetBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressPresetList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        preset=preset,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    preset: SetEgressPresetPreset,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetEgressPresetBody,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressPresetList, ErrorBody]]:
    """ 启用或停用内置预设

     租户管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        preset (SetEgressPresetPreset):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetEgressPresetBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressPresetList, ErrorBody]
     """


    return sync_detailed(
        preset=preset,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    preset: SetEgressPresetPreset,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetEgressPresetBody,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressPresetList, ErrorBody]]:
    """ 启用或停用内置预设

     租户管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        preset (SetEgressPresetPreset):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetEgressPresetBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressPresetList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        preset=preset,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    preset: SetEgressPresetPreset,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetEgressPresetBody,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressPresetList, ErrorBody]]:
    """ 启用或停用内置预设

     租户管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        preset (SetEgressPresetPreset):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetEgressPresetBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressPresetList, ErrorBody]
     """


    return (await asyncio_detailed(
        preset=preset,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
