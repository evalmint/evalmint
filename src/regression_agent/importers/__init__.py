"""Trace importers behind one interface.

Each importer turns a source export into normalized Trace records and reports bad entries
with their location instead of failing the whole file. Week 2 adds otel, langfuse, langsmith.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from pathlib import Path
from typing import Protocol

from ..schema import Trace


@dataclass
class ImportResult:
    traces: list[Trace] = field(default_factory=list)
    errors: list[str] = field(default_factory=list)


class Importer(Protocol):
    name: str

    def load(self, path: Path) -> ImportResult: ...


def registry() -> dict[str, Importer]:
    from .jsonl import JsonlImporter

    return {i.name: i for i in (JsonlImporter(),)}


def get_importer(name: str) -> Importer:
    reg = registry()
    if name not in reg:
        raise ValueError(f"unknown trace format '{name}'; available: {', '.join(sorted(reg))}")
    return reg[name]
