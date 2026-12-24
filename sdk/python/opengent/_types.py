"""Shared sentinel, upload file wrapper, and base model codec for generated SDK models."""

from __future__ import annotations

import datetime
import re
import sys
import types
from collections.abc import Mapping
from dataclasses import dataclass
from enum import Enum, IntEnum
from typing import (
    IO,
    Any,
    BinaryIO,
    ClassVar,
    ForwardRef,
    Generic,
    Literal,
    TypeVar,
    Union,
    get_args,
    get_origin,
    get_type_hints,
)
from uuid import UUID

from attrs import define, field, fields
from dateutil.parser import isoparse


class Unset:
    """Sentinel distinguishing an omitted field from explicit ``None``."""

    def __bool__(self) -> Literal[False]:
        return False

    def __repr__(self) -> str:
        return "UNSET"


UNSET: Unset = Unset()

FileContent = IO[bytes] | bytes | str
FileTypes = tuple[str | None, FileContent, str | None] | tuple[str | None, FileContent, str | None, Mapping[str, str]]
RequestFiles = list[tuple[str, FileTypes]]


@define
class File:
    """Payload wrapper for multipart file uploads."""

    payload: BinaryIO
    file_name: str | None = None
    mime_type: str | None = None

    def to_tuple(self) -> FileTypes:
        return self.file_name, self.payload, self.mime_type


class _StrEnum(str, Enum):
    def __str__(self) -> str:
        return str(self.value)


class _SandboxDriver(_StrEnum):
    """Accept registered extension keys without mutating the built-in member table."""

    @classmethod
    def _missing_(cls, value: object) -> _SandboxDriver | None:
        if not isinstance(value, str) or not re.fullmatch(r"[a-z][a-z0-9-]{0,31}", value):
            return None
        member = str.__new__(cls, value)
        member._name_ = value
        member._value_ = value
        return member


class _IntEnum(IntEnum):
    def __str__(self) -> str:
        return str(self.value)


@dataclass(frozen=True)
class _FieldSpec:
    attr: str
    wire: str
    tp: Any
    optional: bool


@dataclass(frozen=True)
class _ModelPlan:
    fields: tuple[_FieldSpec, ...]
    has_extra: bool
    extra_value_type: Any


_PLANS: dict[type[_Model], _ModelPlan] = {}
_T = TypeVar("_T", bound="_Model")
_V = TypeVar("_V")


def _union_parts(tp: Any) -> tuple[Any, ...]:
    if get_origin(tp) in (Union, types.UnionType):
        return get_args(tp)
    return (tp,)


def _resolve_ref(tp: Any, ns: dict[str, Any]) -> Any:
    name = tp.__forward_arg__ if isinstance(tp, ForwardRef) else (tp if isinstance(tp, str) else None)
    if name is not None:
        return ns.get(name, Any)
    return tp


def _extra_value_type(cls: type[_Model]) -> tuple[bool, Any]:
    if not issubclass(cls, _ExtraModel):
        return False, Any
    ns = sys.modules[cls.__module__].__dict__
    for base in getattr(cls, "__orig_bases__", ()):
        if get_origin(base) is _ExtraModel:
            args = get_args(base)
            if args:
                return True, _resolve_ref(args[0], ns)
    return True, Any


def _plan_for(cls: type[_Model]) -> _ModelPlan:
    plan = _PLANS.get(cls)
    if plan is not None:
        return plan
    hints = get_type_hints(cls)
    wire_names = cls._wire_names
    specs: list[_FieldSpec] = []
    for f in fields(cls):
        if f.name == "additional_properties" or not f.init:
            continue
        tp = hints.get(f.name, Any)
        optional = Unset in _union_parts(tp)
        specs.append(_FieldSpec(f.name, wire_names.get(f.name) or f.name, tp, optional))
    has_extra, extra_tp = _extra_value_type(cls)
    plan = _ModelPlan(tuple(specs), has_extra, extra_tp)
    _PLANS[cls] = plan
    return plan


def _encode(val: Any) -> Any:
    if isinstance(val, _Model):
        return val.to_dict()
    if isinstance(val, Enum):
        return val.value
    if isinstance(val, datetime.datetime | datetime.date):
        return val.isoformat()
    if isinstance(val, UUID):
        return str(val)
    if isinstance(val, list):
        return [_encode(item) for item in val]
    if isinstance(val, dict):
        return {k: _encode(v) for k, v in val.items()}
    return val


def _decode(tp: Any, val: Any) -> Any:
    if isinstance(val, Unset):
        return val
    parts = _union_parts(tp)
    if len(parts) > 1:
        allow_none = type(None) in parts
        allow_unset = Unset in parts
        if val is None:
            if allow_none:
                return None
            return UNSET if allow_unset else None
        inner = [p for p in parts if p is not Unset and p is not type(None)]
        if len(inner) == 1:
            return _decode(inner[0], val)
        for cand in inner:
            try:
                return _decode(cand, val)
            except (TypeError, ValueError, KeyError):
                continue
        return val
    if tp is Any or tp is object:
        return val
    origin = get_origin(tp)
    if origin is list:
        if val is None:
            return []
        item_tp = get_args(tp)[0]
        return [_decode(item_tp, item) for item in val]
    if origin is dict:
        args = get_args(tp)
        val_tp = args[1] if len(args) > 1 else Any
        return {k: _decode(val_tp, v) for k, v in val.items()}
    if val is None:
        return None
    if isinstance(tp, type):
        if issubclass(tp, _Model):
            return tp.from_dict(val)
        if issubclass(tp, Enum):
            return tp(val)
        if tp is datetime.datetime:
            return isoparse(val) if isinstance(val, str) else val
        if tp is datetime.date:
            return isoparse(val).date() if isinstance(val, str) else val
        if tp is UUID:
            return UUID(val) if isinstance(val, str) else val
    return val


@define
class _Model:
    """Base class for generated OpenAPI object schemas."""

    _strict: ClassVar[bool] = False
    _wire_names: ClassVar[dict[str, str]] = {}

    def to_dict(self) -> dict[str, Any]:
        plan = _plan_for(type(self))
        out: dict[str, Any] = {}
        if isinstance(self, _ExtraModel):
            for k, v in self.additional_properties.items():
                out[k] = _encode(v)
        for f in plan.fields:
            v = getattr(self, f.attr)
            if not isinstance(v, Unset):
                out[f.wire] = _encode(v)
        return out

    @classmethod
    def from_dict(cls: type[_T], src_dict: Mapping[str, Any]) -> _T:
        d = dict(src_dict)
        plan = _plan_for(cls)
        kwargs: dict[str, Any] = {}
        for f in plan.fields:
            if f.wire in d:
                kwargs[f.attr] = _decode(f.tp, d.pop(f.wire))
            elif f.optional:
                kwargs[f.attr] = UNSET
            else:
                raise KeyError(f.wire)
        if cls._strict and d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")
        obj = cls(**kwargs)
        if isinstance(obj, _ExtraModel):
            extra_tp = plan.extra_value_type
            obj.additional_properties = d if extra_tp is Any else {k: _decode(extra_tp, v) for k, v in d.items()}
        return obj


@define
class _ExtraModel(_Model, Generic[_V]):
    """Base class for models that preserve undeclared JSON properties."""

    additional_properties: dict[str, _V] = field(init=False, factory=dict)

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> _V:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: _V) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties


__all__ = ["UNSET", "File", "FileContent", "FileTypes", "RequestFiles", "Unset"]
