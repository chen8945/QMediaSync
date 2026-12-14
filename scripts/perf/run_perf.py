#!/usr/bin/env python3
"""QMediaSync performance test runner and aggregator.

Executes heavy `//go:build perf` scenarios in isolated `go test` subprocesses
and existing microbenchmarks (`microbench`), aggregates formal round medians by
`(scenario, variant)`, and writes `summary.json` and `summary.md`.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime, timezone
import json
from pathlib import Path
import re
import shlex
import statistics
import subprocess
import sys
import tempfile
import time
from typing import Any


REPO_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_BACKEND_DIR = REPO_ROOT / "backend"

VALID_ENGINES = ("sqlite", "pg18")
CANONICAL_METRICS = ("duration_ms", "throughput", "p50", "p95", "p99", "error_count")
METRIC_ALIASES: dict[str, tuple[str, ...]] = {
    "duration_ms": ("duration_ms",),
    "throughput": ("throughput", "throughput_ops", "ops_per_sec", "throughput_per_sec"),
    "p50": ("p50", "p50_ms", "latency_p50_ms"),
    "p95": ("p95", "p95_ms", "latency_p95_ms"),
    "p99": ("p99", "p99_ms", "latency_p99_ms"),
    "error_count": ("error_count", "errors"),
}

BENCH_LINE_RE = re.compile(r"^(Benchmark\S+)\s+(\d+)\s+(.*)$")
BENCH_NUMBER_RE = re.compile(r"^[+-]?(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?$")


@dataclass(frozen=True)
class ScenarioSpec:
    id: str
    kind: str  # "db" | "non-db" | "bench"
    package: str | None = None
    test_pattern: str | None = None
    packages: tuple[str, ...] = ()
    benchmarks: tuple[str, ...] = ()
    optional_envs: tuple[str, ...] = ()
    description: str = ""


SCENARIOS: dict[str, ScenarioSpec] = {
    # A. 17 dual-engine DB scenarios (QMS_BENCH_ENGINE=sqlite|pg18)
    "db-pool": ScenarioSpec(
        id="db-pool",
        kind="db",
        package="./internal/database/migration",
        test_pattern="^TestPerfDBPool$",
        description="Database connection pool mixed R/W, batch upsert & hot-row write contention",
    ),
    "strm-sync": ScenarioSpec(
        id="strm-sync",
        kind="db",
        package="./internal/strm/sync",
        test_pattern="^TestPerfSTRMSync$",
        description="STRM sync pipeline & ledger persistence",
    ),
    "position-cache": ScenarioSpec(
        id="position-cache",
        kind="db",
        package="./internal/models",
        test_pattern="^TestPerfPositionCache$",
        description="Position cache & model lookup queries",
    ),
    "emby-sync": ScenarioSpec(
        id="emby-sync",
        kind="db",
        package="./internal/medialibrary/emby",
        test_pattern="^TestPerfEmbySync$",
        optional_envs=("QMS_BENCH_EMBY_ID_MODE=numeric|guid",),
        description="Emby library sync snapshot pipeline",
    ),
    "emby-webhook": ScenarioSpec(
        id="emby-webhook",
        kind="db",
        package="./internal/medialibrary/emby",
        test_pattern="^TestPerfEmbyWebhookBurst$",
        optional_envs=("QMS_BENCH_EMBY_WEBHOOK_EVENTS=<N>",),
        description="Emby webhook burst ingestion",
    ),
    "transfer-queue": ScenarioSpec(
        id="transfer-queue",
        kind="db",
        package="./internal/transfer",
        test_pattern="^TestPerfTransferQueue$",
        description="Bounded upload/download transfer queue",
    ),
    "auth-middleware": ScenarioSpec(
        id="auth-middleware",
        kind="db",
        package="./internal/web/controllers",
        test_pattern="^TestPerfAuthMiddleware$",
        description="HTTP auth middleware & session validation",
    ),
    "request-stat-writer": ScenarioSpec(
        id="request-stat-writer",
        kind="db",
        package="./internal/app",
        test_pattern="^TestPerfRequestStatWriter$",
        description="Request error/stat async batch writer",
    ),
    "backup-restore": ScenarioSpec(
        id="backup-restore",
        kind="db",
        package="./internal/backup",
        test_pattern="^TestPerfBackupRestore$",
        optional_envs=("QMS_BENCH_BACKUP_NATIVE_RESTORE=1",),
        description="Logical backup export & restore",
    ),
    "scrape": ScenarioSpec(
        id="scrape",
        kind="db",
        package="./internal/scrape",
        test_pattern="^TestPerfScrape$",
        optional_envs=("QMS_BENCH_SCRAPE_THREADS=4|8",),
        description="Scrape scan, recognition & rename",
    ),
    "strm-pipeline": ScenarioSpec(
        id="strm-pipeline",
        kind="db",
        package="./internal/strm/sync",
        test_pattern="^TestPerfStrmPipeline$",
        optional_envs=("QMS_BENCH_STRM_WORKERS=1|2|4",),
        description="Concurrent STRM generation worker pipeline",
    ),
    "database-cleanup": ScenarioSpec(
        id="database-cleanup",
        kind="db",
        package="./internal/database/cleanup",
        test_pattern="^TestPerfDatabaseCleanup$",
        description="Historical retention & batch cleanup",
    ),
    "scrape-rollback": ScenarioSpec(
        id="scrape-rollback",
        kind="db",
        package="./internal/scrape",
        test_pattern="^TestPerfScrapeRollback$",
        description="Bulk scrape rollback DB reference check & cloud InspectDir pagination",
    ),
    "dir-upload-cleanup": ScenarioSpec(
        id="dir-upload-cleanup",
        kind="db",
        package="./internal/models",
        test_pattern="^TestPerfDirectoryUploadCleanupScale$",
        description="Directory upload rule cleanup cancel & pending cleanup scan over 50k historical upload_tasks",
    ),
    "strm-resync-local-openlist": ScenarioSpec(
        id="strm-resync-local-openlist",
        kind="db",
        package="./internal/strm/sync",
        test_pattern="^TestPerfStrmResyncLocalOpenList$",
        optional_envs=("QMS_BENCH_RESYNC_FILES=<N>",),
        description="Local & OpenList CompareExisting incremental no-op re-sync at 20k STRM files",
    ),
    "webhook-dedup": ScenarioSpec(
        id="webhook-dedup",
        kind="db",
        package="./internal/strm/sync",
        test_pattern="^TestPerfWebhookDedupBurst$",
        optional_envs=("QMS_BENCH_WEBHOOK_WORKERS=<N>", "QMS_BENCH_WEBHOOK_OPS=<N>"),
        description="High-concurrency single+batch webhook dedup over active & historical tasks",
    ),
    "upload-backoff": ScenarioSpec(
        id="upload-backoff",
        kind="db",
        package="./internal/transfer",
        test_pattern="^TestPerfUploadBackoffScale$",
        description="Upload queue status-5 backoff accumulation alongside healthy status-0 uploads",
    ),
    # B. 10 non-DB / subsystem scenarios (run once)
    "memory-cache": ScenarioSpec(
        id="memory-cache",
        kind="non-db",
        package="./internal/db",
        test_pattern="^TestPerfMemoryCache$",
        description="20 MiB in-memory cache 64-worker concurrent Get/Set/Delete throughput",
    ),
    "cloud-browser": ScenarioSpec(
        id="cloud-browser",
        kind="non-db",
        package="./internal/cloud/browser",
        test_pattern="^TestPerfCloudBrowser$",
        description="Cloud directory browser sort & LRU batch cache",
    ),
    "config-runtime": ScenarioSpec(
        id="config-runtime",
        kind="non-db",
        package="./internal/config/runtime",
        test_pattern="^TestPerfConfigRuntime$",
        description="Runtime config atomic snapshot read/publish",
    ),
    "v115-rate-limit": ScenarioSpec(
        id="v115-rate-limit",
        kind="non-db",
        package="./internal/cloud/v115/openapi",
        test_pattern="^TestPerfV115RateLimit$",
        description="115 OpenAPI rate-limiter & executor throughput",
    ),
    "log-stream": ScenarioSpec(
        id="log-stream",
        kind="non-db",
        package="./internal/logging/stream",
        test_pattern="^TestPerfLogStream$",
        description="SSE log tailer & stream replay",
    ),
    "directory-upload": ScenarioSpec(
        id="directory-upload",
        kind="non-db",
        package="./internal/strm/upload",
        test_pattern="^TestPerfDirectoryUpload$",
        description="Directory monitor upload event processing",
    ),
    "emby302-cache": ScenarioSpec(
        id="emby302-cache",
        kind="non-db",
        package="./internal/proxy/emby302/web",
        test_pattern="^TestPerfEmby302Cache$",
        description="Emby 302 playback cache & route dispatch",
    ),
    "tls-reloader": ScenarioSpec(
        id="tls-reloader",
        kind="non-db",
        package="./internal/proxy/http",
        test_pattern="^TestPerfTLSReloader$",
        description="CertReloader concurrent TLS handshake hot reload & corrupted cert fallback",
    ),
    "runtime-gate": ScenarioSpec(
        id="runtime-gate",
        kind="non-db",
        package="./internal/web/controllers",
        test_pattern="^TestPerfRuntimeGate$",
        description="Runtime request gating, restore maintenance middleware & graceful drain",
    ),
    "dir-upload-stability": ScenarioSpec(
        id="dir-upload-stability",
        kind="non-db",
        package="./internal/strm/upload",
        test_pattern="^TestPerfDirectoryUploadScanStability$",
        optional_envs=("QMS_BENCH_STABILITY_FILES=<N>",),
        description="Directory upload full scan, stability ticks & recentlyQueued burst at 5k files",
    ),
    # C. Existing microbenchmarks (no -tags=perf)
    "microbench": ScenarioSpec(
        id="microbench",
        kind="bench",
        packages=(
            "./internal/config/runtime",
            "./internal/helpers",
            "./internal/logging",
            "./internal/medialibrary/client",
            "./internal/proxy/emby302/util/jsons",
            "./internal/strm/sync",
        ),
        benchmarks=(
            "BenchmarkStoreCurrent",
            "BenchmarkConfigYAML",
            "BenchmarkWindowsPathKey",
            "BenchmarkZipDir",
            "BenchmarkLoggerFiltered",
            "BenchmarkLoggerFiles",
            "BenchmarkRedactSensitiveLog",
            "BenchmarkFetchMediaItemsPage",
            "BenchmarkFromObject",
            "BenchmarkExclusionMatching",
        ),
        description="Existing Go microbenchmarks (10 Benchmark* functions across 6 packages)",
    ),
}

SUITES: dict[str, tuple[str, ...]] = {
    "quick": ("config-runtime", "v115-rate-limit", "microbench"),
    "core": (
        "db-pool",
        "position-cache",
        "emby-webhook",
        "backup-restore",
        "config-runtime",
        "v115-rate-limit",
        "microbench",
    ),
    "non-db": (
        "memory-cache",
        "cloud-browser",
        "config-runtime",
        "v115-rate-limit",
        "log-stream",
        "directory-upload",
        "emby302-cache",
        "tls-reloader",
        "runtime-gate",
        "dir-upload-stability",
    ),
    "db": (
        "db-pool",
        "strm-sync",
        "position-cache",
        "emby-sync",
        "emby-webhook",
        "transfer-queue",
        "auth-middleware",
        "request-stat-writer",
        "backup-restore",
        "scrape",
        "strm-pipeline",
        "database-cleanup",
        "scrape-rollback",
        "dir-upload-cleanup",
        "strm-resync-local-openlist",
        "webhook-dedup",
        "upload-backoff",
    ),
    "microbench": ("microbench",),
    "all": tuple(SCENARIOS.keys()),
}


@dataclass(frozen=True)
class PlannedStep:
    phase: str  # "check-compile" | "warmup" | "round" | "bench"
    scenario: str
    variant: str
    cmd: list[str]
    env_overrides: dict[str, str]
    round_index: int = 0
    total_rounds: int = 0


def parse_engines(raw: str) -> list[str]:
    parts = [p.strip().lower() for p in raw.split(",") if p.strip()]
    if not parts:
        raise ValueError("engines list cannot be empty")
    seen: list[str] = []
    for engine in parts:
        if engine not in VALID_ENGINES:
            raise ValueError(f"unsupported engine {engine!r}; expected one of: {', '.join(VALID_ENGINES)}")
        if engine not in seen:
            seen.append(engine)
    return seen


def parse_scenarios(raw: str) -> list[str]:
    parts = [p.strip().lower() for p in raw.split(",") if p.strip()]
    if not parts:
        raise ValueError("scenarios list cannot be empty")
    seen: list[str] = []
    for item in parts:
        if item not in SCENARIOS:
            raise ValueError(f"unknown scenario {item!r}; use --list to inspect available scenarios")
        if item not in seen:
            seen.append(item)
    return seen


def resolve_suite(name: str) -> list[str]:
    key = name.strip().lower()
    if key not in SUITES:
        raise ValueError(f"unknown suite {name!r}; expected one of: {', '.join(SUITES)}")
    return list(SUITES[key])


def parse_bench_cpu(raw: str) -> str:
    parts = [p.strip() for p in raw.split(",") if p.strip()]
    if not parts:
        raise ValueError("bench-cpu list cannot be empty")
    normalized: list[str] = []
    for part in parts:
        if not part.isdigit() or int(part) < 1:
            raise ValueError(f"invalid --bench-cpu value {part!r}; expected comma-separated positive integers")
        normalized.append(str(int(part)))
    return ",".join(normalized)


def build_compile_check_commands() -> list[list[str]]:
    return [
        ["go", "vet", "-tags=perf", "./..."],
        ["go", "test", "-tags=perf", "-run", "^$", "./..."],
    ]


def build_perf_test_command(spec: ScenarioSpec, timeout: str) -> list[str]:
    if not spec.package or not spec.test_pattern:
        raise ValueError(f"scenario {spec.id} is missing package or test pattern")
    return [
        "go",
        "test",
        "-v",
        "-count=1",
        "-tags=perf",
        f"-timeout={timeout}",
        "-run",
        spec.test_pattern,
        spec.package,
    ]


def build_bench_command(spec: ScenarioSpec, bench_count: int, bench_cpu: str, timeout: str) -> list[str]:
    if not spec.packages:
        raise ValueError(f"scenario {spec.id} is missing benchmark packages")
    return [
        "go",
        "test",
        "-run",
        "^$",
        "-bench=.",
        "-benchmem",
        f"-count={bench_count}",
        f"-cpu={bench_cpu}",
        f"-timeout={timeout}",
        *spec.packages,
    ]


def build_execution_plan(
    scenario_ids: list[str],
    engines: list[str],
    warmup: int,
    rounds: int,
    timeout: str,
    bench_count: int,
    bench_cpu: str,
    check_compile: bool = False,
) -> list[PlannedStep]:
    steps: list[PlannedStep] = []
    if check_compile:
        for cmd in build_compile_check_commands():
            steps.append(
                PlannedStep(
                    phase="check-compile",
                    scenario="COMPILE",
                    variant="tags=perf",
                    cmd=cmd,
                    env_overrides={},
                )
            )

    for sid in scenario_ids:
        spec = SCENARIOS[sid]
        if spec.kind == "bench":
            steps.append(
                PlannedStep(
                    phase="bench",
                    scenario=spec.id,
                    variant="go-bench",
                    cmd=build_bench_command(spec, bench_count=bench_count, bench_cpu=bench_cpu, timeout=timeout),
                    env_overrides={},
                    round_index=1,
                    total_rounds=1,
                )
            )
            continue

        variants = engines if spec.kind == "db" else ["default"]
        cmd = build_perf_test_command(spec, timeout=timeout)
        for variant in variants:
            env_overrides = {"QMS_BENCH_ENGINE": variant} if spec.kind == "db" else {}
            for w in range(1, warmup + 1):
                steps.append(
                    PlannedStep(
                        phase="warmup",
                        scenario=spec.id,
                        variant=variant,
                        cmd=list(cmd),
                        env_overrides=dict(env_overrides),
                        round_index=w,
                        total_rounds=warmup,
                    )
                )
            for r in range(1, rounds + 1):
                steps.append(
                    PlannedStep(
                        phase="round",
                        scenario=spec.id,
                        variant=variant,
                        cmd=list(cmd),
                        env_overrides=dict(env_overrides),
                        round_index=r,
                        total_rounds=rounds,
                    )
                )
    return steps


def _is_number(value: Any) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def _extract_metric(
    payload: dict[str, Any],
    containers: tuple[dict[str, Any], ...],
    keys: tuple[str, ...],
) -> float | int | None:
    for container in (payload, *containers):
        for key in keys:
            val = container.get(key)
            if _is_number(val):
                return val
    return None


def parse_perf_result_line(line: str) -> dict[str, Any] | None:
    marker = "PERF_RESULT:"
    idx = line.find(marker)
    if idx < 0:
        return None
    tail = line[idx + len(marker):].lstrip()
    if not tail.startswith("{"):
        raise ValueError(f"expected JSON object after {marker} in line: {line!r}")
    decoder = json.JSONDecoder()
    try:
        obj, _ = decoder.raw_decode(tail)
    except json.JSONDecodeError as exc:
        raise ValueError(f"invalid JSON after {marker}: {exc}") from exc
    if not isinstance(obj, dict):
        raise ValueError(f"PERF_RESULT payload must be a JSON object, got {type(obj).__name__}")
    return obj


def _variant_identifies_engine(raw_variant: str, engine: str) -> bool:
    low = raw_variant.lower()
    tokens = [engine]
    if engine == "pg18":
        tokens.append("postgres")
    return any(re.search(rf"(?:^|[^a-z0-9]){re.escape(tok)}(?:[^a-z0-9]|$)", low) for tok in tokens)


def _resolve_effective_variant(
    raw_variant: str,
    json_engine: str,
    default_variant: str,
    engine: str | None,
) -> str:
    if engine:
        if not raw_variant:
            return engine
        if _variant_identifies_engine(raw_variant, engine):
            return raw_variant
        if json_engine == engine and raw_variant == "default":
            return engine
        return f"{engine}:{raw_variant}"
    return raw_variant or default_variant


def parse_perf_results(
    stdout: str,
    default_scenario: str,
    default_variant: str,
    engine: str | None = None,
) -> list[dict[str, Any]]:
    records: list[dict[str, Any]] = []
    for line in stdout.splitlines():
        payload = parse_perf_result_line(line)
        if payload is None:
            continue
        containers = tuple(
            sub for sub in (
                payload.get("metrics"),
                payload.get("latency_ms"),
                payload.get("errors"),
            )
            if isinstance(sub, dict)
        )
        raw_scenario = str(payload.get("scenario") or "").strip()
        if not raw_scenario:
            scenario = default_scenario
        elif raw_scenario.lower() in SCENARIOS:
            scenario = raw_scenario.lower()
        else:
            scenario = raw_scenario
        raw_variant = str(payload.get("variant") or "").strip()
        json_engine = str(payload.get("engine") or "").strip().lower()
        variant = _resolve_effective_variant(raw_variant, json_engine, default_variant, engine)

        metrics = {
            metric: _extract_metric(payload, containers, aliases)
            for metric, aliases in METRIC_ALIASES.items()
        }
        records.append(
            {
                "scenario": scenario,
                "variant": variant,
                "metrics": metrics,
                "raw": payload,
            }
        )
    return records


def parse_go_benchmarks(stdout: str) -> list[dict[str, Any]]:
    samples: list[dict[str, Any]] = []
    current_pkg = ""
    for line in stdout.splitlines():
        stripped = line.strip()
        if stripped.startswith("pkg:"):
            current_pkg = stripped[len("pkg:"):].strip()
            continue
        match = BENCH_LINE_RE.match(stripped)
        if not match:
            continue
        tokens = match.group(3).split()
        if len(tokens) < 2 or len(tokens) % 2 != 0:
            continue
        ns_per_op: float | None = None
        mb_per_s: float | None = None
        bytes_per_op: int | None = None
        allocs_per_op: int | None = None
        valid = True
        for idx in range(0, len(tokens), 2):
            raw_val, unit = tokens[idx], tokens[idx + 1]
            if not BENCH_NUMBER_RE.match(raw_val):
                valid = False
                break
            val = float(raw_val)
            if unit == "ns/op":
                ns_per_op = val
            elif unit == "MB/s":
                mb_per_s = val
            elif unit == "B/op":
                bytes_per_op = int(raw_val) if raw_val.isdigit() else int(val)
            elif unit == "allocs/op":
                allocs_per_op = int(raw_val) if raw_val.isdigit() else int(val)
        if not valid or ns_per_op is None:
            continue
        samples.append(
            {
                "package": current_pkg,
                "name": match.group(1),
                "iterations": int(match.group(2)),
                "ns_per_op": ns_per_op,
                "mb_per_s": mb_per_s,
                "bytes_per_op": bytes_per_op,
                "allocs_per_op": allocs_per_op,
            }
        )
    return samples


def aggregate_perf_medians(round_entries: list[dict[str, Any]]) -> list[dict[str, Any]]:
    grouped: dict[tuple[str, str], dict[str, Any]] = {}
    order: list[tuple[str, str]] = []

    for entry in round_entries:
        scenario = entry["scenario"]
        variant = entry["variant"]
        key = (scenario, variant)
        if key not in grouped:
            spec = SCENARIOS.get(scenario)
            grouped[key] = {
                "scenario": scenario,
                "variant": variant,
                "kind": entry.get("kind") or (spec.kind if spec else "unknown"),
                "package": entry.get("package") or (spec.package if spec else ""),
                "passed_rounds": 0,
                "failed_rounds": 0,
                "samples": [],
            }
            order.append(key)
        bucket = grouped[key]
        if entry.get("ok", True):
            bucket["passed_rounds"] += 1
        else:
            bucket["failed_rounds"] += 1
        if entry.get("metrics") is not None:
            bucket["samples"].append(entry["metrics"])

    aggregated: list[dict[str, Any]] = []
    for key in order:
        bucket = grouped[key]
        samples = bucket["samples"]
        medians: dict[str, float | int | None] = {}
        for metric in CANONICAL_METRICS:
            values = [s[metric] for s in samples if s.get(metric) is not None]
            if not values:
                medians[metric] = None
            else:
                med = statistics.median(values)
                if metric == "error_count" and all(isinstance(v, int) for v in values) and float(med).is_integer():
                    medians[metric] = int(med)
                else:
                    medians[metric] = round(float(med), 4) if isinstance(med, float) else med
        aggregated.append(
            {
                "scenario": bucket["scenario"],
                "variant": bucket["variant"],
                "kind": bucket["kind"],
                "package": bucket["package"],
                "rounds": bucket["passed_rounds"] + bucket["failed_rounds"],
                "passed_rounds": bucket["passed_rounds"],
                "failed_rounds": bucket["failed_rounds"],
                "medians": medians,
                "samples": samples,
            }
        )
    return aggregated


def aggregate_benchmarks(bench_samples: list[dict[str, Any]]) -> list[dict[str, Any]]:
    grouped: dict[tuple[str, str], list[dict[str, Any]]] = {}
    order: list[tuple[str, str]] = []
    for sample in bench_samples:
        key = (sample["package"], sample["name"])
        if key not in grouped:
            grouped[key] = []
            order.append(key)
        grouped[key].append(sample)

    results: list[dict[str, Any]] = []
    for pkg, name in order:
        rows = grouped[(pkg, name)]
        medians: dict[str, float | int | None] = {}
        for field in ("ns_per_op", "mb_per_s", "bytes_per_op", "allocs_per_op"):
            vals = [r[field] for r in rows if r.get(field) is not None]
            if not vals:
                medians[field] = None
            else:
                med = statistics.median(vals)
                if field in ("bytes_per_op", "allocs_per_op") and float(med).is_integer():
                    medians[field] = int(med)
                else:
                    medians[field] = round(float(med), 4)
        results.append(
            {
                "package": pkg,
                "name": name,
                "samples_count": len(rows),
                "medians": medians,
            }
        )
    return results


def _fmt_num(val: Any) -> str:
    if val is None:
        return "-"
    if isinstance(val, int):
        return str(val)
    if isinstance(val, float):
        if val.is_integer():
            return str(int(val))
        return f"{val:.2f}"
    return str(val)


def render_summary_markdown(summary: dict[str, Any]) -> str:
    cfg = summary["config"]
    lines: list[str] = [
        "# QMediaSync Performance Summary",
        "",
        f"- Generated at: `{summary['generated_at']}`",
        f"- Scenarios: `{', '.join(cfg['scenarios'])}`",
        f"- DB Engines: `{', '.join(cfg['engines'])}`",
        f"- Warmup / Formal Rounds: `{cfg['warmup']}` / `{cfg['rounds']}`",
        f"- Timeout: `{cfg['timeout']}`",
        f"- Microbench Count / CPU: `{cfg['bench_count']}` / `{cfg['bench_cpu']}`",
        "",
    ]

    results = summary.get("results", [])
    if results:
        lines.extend(
            [
                "## Scenario Medians",
                "",
                "| Scenario | Variant | Kind | Rounds (Pass/Fail) | duration_ms | throughput | p50 | p95 | p99 | error_count |",
                "| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |",
            ]
        )
        for row in results:
            m = row["medians"]
            rounds_col = f"{row['passed_rounds']}/{row['failed_rounds']}"
            lines.append(
                f"| {row['scenario']} | {row['variant']} | {row['kind']} | {rounds_col} | "
                f"{_fmt_num(m.get('duration_ms'))} | {_fmt_num(m.get('throughput'))} | "
                f"{_fmt_num(m.get('p50'))} | {_fmt_num(m.get('p95'))} | "
                f"{_fmt_num(m.get('p99'))} | {_fmt_num(m.get('error_count'))} |"
            )
        lines.append("")

    benchmarks = summary.get("benchmarks", [])
    if benchmarks:
        lines.extend(
            [
                "## Microbenchmarks",
                "",
                "| Package | Benchmark | Samples | ns/op | MB/s | B/op | allocs/op |",
                "| --- | --- | ---: | ---: | ---: | ---: | ---: |",
            ]
        )
        for b in benchmarks:
            m = b["medians"]
            lines.append(
                f"| `{b['package']}` | `{b['name']}` | {b['samples_count']} | "
                f"{_fmt_num(m.get('ns_per_op'))} | {_fmt_num(m.get('mb_per_s'))} | "
                f"{_fmt_num(m.get('bytes_per_op'))} | {_fmt_num(m.get('allocs_per_op'))} |"
            )
        lines.append("")

    warnings = summary.get("warnings", [])
    if warnings:
        lines.extend(["## Warnings", ""])
        for warn in warnings:
            lines.append(f"- {warn}")
        lines.append("")

    failures = summary.get("failures", [])
    if failures:
        lines.extend(["## Failures", ""])
        for fail in failures:
            lines.append(
                f"- `{fail['scenario']}` (`{fail['variant']}` {fail['phase']} #{fail['round']}): "
                f"exit={fail['returncode']} ({fail['message']})"
            )
        lines.append("")

    return "\n".join(lines)


def write_text_lf(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as handle:
        handle.write(content)


def print_list() -> None:
    print("Registered Performance Scenarios:")
    print(f"{'SCENARIO':<28} {'KIND':<8} {'PACKAGE / TARGET':<40} {'TEST / BENCHMARKS'}")
    print("-" * 117)
    for spec in SCENARIOS.values():
        if spec.kind == "bench":
            target = f"{len(spec.packages)} packages ({', '.join(spec.packages)})"
            detail = f"{len(spec.benchmarks)} benchmarks: {', '.join(spec.benchmarks)}"
        else:
            target = spec.package or ""
            detail = f"-run {spec.test_pattern!r}"
            if spec.optional_envs:
                detail += f"  [env: {', '.join(spec.optional_envs)}]"
        print(f"{spec.id:<28} {spec.kind:<8} {target:<40} {detail}")

    print("\nBuilt-in Suites:")
    for name, members in SUITES.items():
        print(f"  {name:<11}: {', '.join(members)}")


def format_dry_run_step(step: PlannedStep, has_pg_dsn: bool) -> str:
    env_parts = [f"{k}={v}" for k, v in step.env_overrides.items()]
    if has_pg_dsn and step.env_overrides.get("QMS_BENCH_ENGINE") == "pg18":
        env_parts.append("QMS_BENCH_PG_ADMIN_DSN=<redacted>")
    env_prefix = (" ".join(env_parts) + " ") if env_parts else ""
    if step.phase in ("warmup", "round"):
        label = f"[{step.phase} {step.round_index}/{step.total_rounds}] {step.scenario} ({step.variant})"
    else:
        label = f"[{step.phase}] {step.scenario} ({step.variant})"
    return f"{label}: {env_prefix}{shlex.join(step.cmd)}"


def resolve_output_dir(raw: str | None) -> Path:
    if raw:
        return Path(raw).expanduser().resolve()
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    return Path(tempfile.gettempdir()) / f"qms-perf-{stamp}"


def execute_plan(
    steps: list[PlannedStep],
    backend_dir: Path,
    output_dir: Path,
    pg_admin_dsn: str | None,
    config_summary: dict[str, Any],
) -> tuple[int, dict[str, Any]]:
    import os

    output_dir.mkdir(parents=True, exist_ok=True)
    logs_dir = output_dir / "logs"
    logs_dir.mkdir(parents=True, exist_ok=True)

    round_entries: list[dict[str, Any]] = []
    bench_samples: list[dict[str, Any]] = []
    failures: list[dict[str, Any]] = []
    warnings: list[str] = []

    base_env = os.environ.copy()
    if pg_admin_dsn is not None:
        base_env["QMS_BENCH_PG_ADMIN_DSN"] = pg_admin_dsn

    for idx, step in enumerate(steps, start=1):
        env = base_env.copy()
        env.update(step.env_overrides)
        started = time.monotonic()
        print(
            f"[{idx}/{len(steps)}] {step.phase} {step.scenario} ({step.variant})...",
            flush=True,
        )
        proc = subprocess.run(
            step.cmd,
            cwd=str(backend_dir),
            env=env,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
        )
        elapsed_ms = round((time.monotonic() - started) * 1000.0, 2)

        safe_variant = re.sub(r"[^A-Za-z0-9_.-]+", "_", step.variant)
        if step.phase in ("warmup", "round"):
            log_name = f"{step.scenario}_{safe_variant}_{step.phase}_{step.round_index}.log"
        elif step.phase == "check-compile":
            log_name = f"check_compile_{idx}.log"
        else:
            log_name = f"{step.scenario}_{safe_variant}.log"
        combined_log = proc.stdout
        if proc.stderr:
            combined_log += ("\n" if combined_log and not combined_log.endswith("\n") else "") + proc.stderr
        write_text_lf(logs_dir / log_name, combined_log)

        if step.phase == "check-compile":
            if proc.returncode != 0:
                failures.append(
                    {
                        "scenario": step.scenario,
                        "variant": step.variant,
                        "phase": step.phase,
                        "round": idx,
                        "returncode": proc.returncode,
                        "message": f"command failed: {shlex.join(step.cmd)}",
                    }
                )
                print(proc.stderr or proc.stdout, file=sys.stderr)
                break
            continue

        if step.phase == "warmup":
            if proc.returncode != 0:
                failures.append(
                    {
                        "scenario": step.scenario,
                        "variant": step.variant,
                        "phase": step.phase,
                        "round": step.round_index,
                        "returncode": proc.returncode,
                        "message": f"warmup failed in {elapsed_ms}ms (see logs/{log_name})",
                    }
                )
            continue

        if step.phase == "bench":
            parsed_bench = parse_go_benchmarks(proc.stdout)
            bench_samples.extend(parsed_bench)
            if proc.returncode != 0:
                failures.append(
                    {
                        "scenario": step.scenario,
                        "variant": step.variant,
                        "phase": step.phase,
                        "round": 1,
                        "returncode": proc.returncode,
                        "message": f"benchmark failed (see logs/{log_name})",
                    }
                )
            elif not parsed_bench:
                warnings.append(f"{step.scenario} ({step.variant}) exited 0 with no benchmark lines")
            continue

        # Formal perf round
        spec = SCENARIOS[step.scenario]
        engine = step.variant if spec.kind == "db" else None
        try:
            parsed = parse_perf_results(
                proc.stdout,
                default_scenario=step.scenario,
                default_variant=step.variant,
                engine=engine,
            )
        except ValueError as exc:
            failures.append(
                {
                    "scenario": step.scenario,
                    "variant": step.variant,
                    "phase": step.phase,
                    "round": step.round_index,
                    "returncode": proc.returncode,
                    "message": str(exc),
                }
            )
            round_entries.append(
                {
                    "scenario": step.scenario,
                    "variant": step.variant,
                    "kind": spec.kind,
                    "package": spec.package or "",
                    "ok": False,
                    "metrics": None,
                }
            )
            continue

        if proc.returncode != 0:
            failures.append(
                {
                    "scenario": step.scenario,
                    "variant": step.variant,
                    "phase": step.phase,
                    "round": step.round_index,
                    "returncode": proc.returncode,
                    "message": f"round failed in {elapsed_ms}ms (see logs/{log_name})",
                }
            )
            if parsed:
                for item in parsed:
                    round_entries.append(
                        {
                            "scenario": item["scenario"],
                            "variant": item["variant"],
                            "kind": spec.kind,
                            "package": spec.package or "",
                            "ok": False,
                            "metrics": item["metrics"],
                        }
                    )
            else:
                round_entries.append(
                    {
                        "scenario": step.scenario,
                        "variant": step.variant,
                        "kind": spec.kind,
                        "package": spec.package or "",
                        "ok": False,
                        "metrics": None,
                    }
                )
            continue

        if not parsed:
            warnings.append(
                f"{step.scenario} ({step.variant}) round {step.round_index} exited 0 without PERF_RESULT line (see logs/{log_name})"
            )
            round_entries.append(
                {
                    "scenario": step.scenario,
                    "variant": step.variant,
                    "kind": spec.kind,
                    "package": spec.package or "",
                    "ok": True,
                    "metrics": None,
                }
            )
            continue

        for item in parsed:
            round_entries.append(
                {
                    "scenario": item["scenario"],
                    "variant": item["variant"],
                    "kind": spec.kind,
                    "package": spec.package or "",
                    "ok": True,
                    "metrics": item["metrics"],
                }
            )

    summary = {
        "generated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "backend_dir": str(backend_dir),
        "output_dir": str(output_dir),
        "config": config_summary,
        "results": aggregate_perf_medians(round_entries),
        "benchmarks": aggregate_benchmarks(bench_samples),
        "warnings": warnings,
        "failures": failures,
    }
    write_text_lf(output_dir / "summary.json", json.dumps(summary, indent=2, ensure_ascii=False) + "\n")
    write_text_lf(output_dir / "summary.md", render_summary_markdown(summary))
    return (1 if failures else 0), summary


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="QMediaSync performance test runner and median aggregator.",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="List all registered scenarios and built-in suites, then exit.",
    )
    parser.add_argument(
        "--check-compile",
        action="store_true",
        help="Run compile-only anti-rot checks in backend/: go vet -tags=perf ./... and go test -tags=perf -run='^$' ./...",
    )
    target = parser.add_mutually_exclusive_group()
    target.add_argument(
        "--suite",
        help=f"Built-in suite to run ({', '.join(SUITES)}).",
    )
    target.add_argument(
        "--scenarios",
        help="Comma-separated scenario names (case-insensitive, e.g. db-pool,position-cache,config-runtime,microbench).",
    )
    parser.add_argument(
        "--engines",
        default="sqlite",
        help="Comma-separated DB engines for db scenarios: sqlite,pg18 (default: sqlite).",
    )
    parser.add_argument(
        "--pg-admin-dsn",
        default=None,
        help="PostgreSQL admin DSN forwarded via QMS_BENCH_PG_ADMIN_DSN to child processes.",
    )
    parser.add_argument(
        "--warmup",
        type=int,
        default=1,
        help="Warmup subprocess count per (scenario, variant) before formal rounds (default: 1).",
    )
    parser.add_argument(
        "--rounds",
        type=int,
        default=3,
        help="Formal subprocess measurement rounds per (scenario, variant) (default: 3).",
    )
    parser.add_argument(
        "--timeout",
        default="20m",
        help="Go test timeout duration (default: 20m).",
    )
    parser.add_argument(
        "--bench-count",
        type=int,
        default=5,
        help="Iteration count (-count) for microbench microbenchmarks (default: 5).",
    )
    parser.add_argument(
        "--bench-cpu",
        default="1,8",
        help="Comma-separated GOMAXPROCS (-cpu) values for microbench microbenchmarks (default: 1,8).",
    )
    parser.add_argument(
        "--output-dir",
        default=None,
        help="Output directory for logs, summary.json, and summary.md (defaults to system temp dir).",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Print planned commands without executing or writing output files.",
    )
    return parser


def main(argv: list[str] | None = None, backend_dir: Path = DEFAULT_BACKEND_DIR) -> int:
    import os

    parser = build_arg_parser()
    args = parser.parse_args(argv)

    if args.list:
        print_list()
        return 0

    if not args.check_compile and not args.suite and not args.scenarios:
        parser.error("specify one of --list, --check-compile, --suite, or --scenarios")

    if args.warmup < 0:
        parser.error("--warmup must be >= 0")
    if args.rounds < 1:
        parser.error("--rounds must be >= 1")
    if args.bench_count < 1:
        parser.error("--bench-count must be >= 1")
    timeout = args.timeout.strip()
    if not timeout or any(ch.isspace() for ch in timeout):
        parser.error("--timeout must be a non-empty Go duration string without whitespace")

    try:
        engines = parse_engines(args.engines)
        bench_cpu = parse_bench_cpu(args.bench_cpu)
        if args.suite:
            scenario_ids = resolve_suite(args.suite)
        elif args.scenarios:
            scenario_ids = parse_scenarios(args.scenarios)
        else:
            scenario_ids = []
    except ValueError as exc:
        parser.error(str(exc))

    steps = build_execution_plan(
        scenario_ids=scenario_ids,
        engines=engines,
        warmup=args.warmup,
        rounds=args.rounds,
        timeout=timeout,
        bench_count=args.bench_count,
        bench_cpu=bench_cpu,
        check_compile=args.check_compile,
    )

    if args.dry_run:
        has_pg_dsn = bool(args.pg_admin_dsn or os.environ.get("QMS_BENCH_PG_ADMIN_DSN"))
        print(f"Backend working directory: {backend_dir}")
        for step in steps:
            print(format_dry_run_step(step, has_pg_dsn=has_pg_dsn))
        return 0

    if not backend_dir.is_dir():
        print(f"backend directory not found: {backend_dir}", file=sys.stderr)
        return 1

    if args.check_compile and not scenario_ids:
        for cmd in build_compile_check_commands():
            print(f"[check-compile] {shlex.join(cmd)}", flush=True)
            proc = subprocess.run(cmd, cwd=str(backend_dir))
            if proc.returncode != 0:
                return proc.returncode
        return 0

    output_dir = resolve_output_dir(args.output_dir)
    config_summary = {
        "scenarios": scenario_ids,
        "engines": engines,
        "warmup": args.warmup,
        "rounds": args.rounds,
        "timeout": timeout,
        "bench_count": args.bench_count,
        "bench_cpu": bench_cpu,
    }
    exit_code, _ = execute_plan(
        steps=steps,
        backend_dir=backend_dir,
        output_dir=output_dir,
        pg_admin_dsn=args.pg_admin_dsn,
        config_summary=config_summary,
    )
    print(f"Summary written to: {output_dir / 'summary.json'} and {output_dir / 'summary.md'}")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
