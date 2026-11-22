"""evalmint.toml loader. Unknown keys are errors, so a typo cannot silently switch a gate rule off."""

from __future__ import annotations

import tomllib
from pathlib import Path

SCHEMA: dict[str, set[str] | None] = {
    "gate.absolute": {"min_pass_rate", "max_p95_latency_ms", "max_mean_cost_usd"},
    "gate.relative": {"max_pass_rate_drop_pp", "max_category_cases_lost", "max_newly_failing",
                      "max_cost_increase_pct", "max_p95_latency_increase_pct"},
    "gate.floors": None,  # free-form: category name -> minimum pass rate
    "gate.critical": {"tag"},
    "gate.grader": {"min_agreement", "min_kappa"},
    "redact": {"hook", "on_import"},
    "switch": {"min_savings_pct", "min_speedup_pct", "wait_gap_pp"},
    "run": {"timeout_s", "only_approved"},
}
TOP = {"gate", "redact", "switch", "run", "project"}


class ConfigError(ValueError):
    pass


def validate(cfg: dict) -> dict:
    for k in cfg:
        if k not in TOP:
            raise ConfigError(f"unknown section [{k}]; known: {', '.join(sorted(TOP))}")
    for k in cfg.get("gate", {}):
        if f"gate.{k}" not in SCHEMA:
            raise ConfigError(f"unknown section [gate.{k}]")
    for section, allowed in SCHEMA.items():
        node = cfg
        for part in section.split("."):
            node = node.get(part, {}) if isinstance(node, dict) else {}
        if not isinstance(node, dict):
            raise ConfigError(f"[{section}] must be a table")
        if section == "gate.floors":
            for cat, v in node.items():
                if not isinstance(v, (int, float)) or not 0 <= v <= 1:
                    raise ConfigError(f"[gate.floors] {cat} must be a pass rate between 0 and 1")
            continue
        for key, v in node.items():
            if allowed is not None and key not in allowed:
                raise ConfigError(f"unknown key '{key}' in [{section}]; known: {', '.join(sorted(allowed))}")
    return cfg


def load_config(path: str | Path | None) -> dict:
    if path is None:
        return {}
    p = Path(path)
    if not p.exists():
        raise ConfigError(f"config file {p} not found")
    try:
        return validate(tomllib.loads(p.read_text(encoding="utf-8")))
    except tomllib.TOMLDecodeError as e:
        raise ConfigError(f"{p}: {e}") from None
