"""Base class and helpers for the generated models."""

from __future__ import annotations

import re
from dataclasses import dataclass, field, fields
from datetime import datetime
from typing import Any, Dict, Optional, Type, TypeVar

T = TypeVar("T", bound="Model")

_FRACTION = re.compile(r"(\.\d{6})\d+")


def _dt(v: Any) -> Optional[datetime]:
    """Parse an RFC 3339 timestamp (Go emits up to 9 fraction digits and a Z suffix)."""
    if v is None or v == "":
        return None
    if isinstance(v, datetime):
        return v
    s = str(v).replace("Z", "+00:00")
    s = _FRACTION.sub(r"\1", s)
    try:
        return datetime.fromisoformat(s)
    except ValueError:
        return None


def _nz(v: Any, zero: Any) -> Any:
    """Zero value for a missing or null primitive."""
    return zero if v is None else v


def _obj(cls: Type[T], v: Any) -> Optional[T]:
    if v is None:
        return None
    if isinstance(v, cls):
        return v
    return cls.from_dict(v)


@dataclass(repr=False)
class Model:
    """Base of every API model.

    Attributes use snake_case. The JSON object the server sent stays available as ``raw``
    (and through ``model["camelCaseKey"]``), so fields newer than this SDK are not lost.
    """

    raw: Dict[str, Any] = field(default_factory=dict, compare=False)

    @classmethod
    def from_dict(cls: Type[T], d: Dict[str, Any]) -> T:  # pragma: no cover - overridden
        return cls(raw=d)

    def to_dict(self) -> Dict[str, Any]:
        """The JSON object as received."""
        return dict(self.raw)

    def __getitem__(self, key: str) -> Any:
        return self.raw[key]

    def get(self, key: str, default: Any = None) -> Any:
        return self.raw.get(key, default)

    def __repr__(self) -> str:
        parts = []
        for f in fields(self):
            if f.name == "raw":
                continue
            v = getattr(self, f.name)
            if v in (None, "", [], {}, False, 0):
                continue
            if isinstance(v, Model):
                continue
            parts.append(f"{f.name}={v!r}")
            if len(parts) >= 6:
                parts.append("...")
                break
        return f"{type(self).__name__}({', '.join(parts)})"
