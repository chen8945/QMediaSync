"""Unit tests for scripts/perf/run_perf.py (no database or heavy load tests)."""

from __future__ import annotations

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPT_PATH = REPO_ROOT / "scripts" / "perf" / "run_perf.py"


def _load_runner():
    spec = importlib.util.spec_from_file_location("run_perf", SCRIPT_PATH)
    module = importlib.util.module_from_spec(spec)
    assert spec and spec.loader
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


run_perf = _load_runner()


class PerfRunnerRegistryTest(unittest.TestCase):
    def test_scenario_registry_matches_contract(self):
        expected_db = {
            "db-pool": ("./internal/database/migration", "^TestPerfDBPool$"),
            "strm-sync": ("./internal/strm/sync", "^TestPerfSTRMSync$"),
            "position-cache": ("./internal/models", "^TestPerfPositionCache$"),
            "emby-sync": ("./internal/medialibrary/emby", "^TestPerfEmbySync$"),
            "emby-webhook": ("./internal/medialibrary/emby", "^TestPerfEmbyWebhookBurst$"),
            "transfer-queue": ("./internal/transfer", "^TestPerfTransferQueue$"),
            "auth-middleware": ("./internal/web/controllers", "^TestPerfAuthMiddleware$"),
            "request-stat-writer": ("./internal/app", "^TestPerfRequestStatWriter$"),
            "backup-restore": ("./internal/backup", "^TestPerfBackupRestore$"),
            "scrape": ("./internal/scrape", "^TestPerfScrape$"),
            "strm-pipeline": ("./internal/strm/sync", "^TestPerfStrmPipeline$"),
            "database-cleanup": ("./internal/database/cleanup", "^TestPerfDatabaseCleanup$"),
            "scrape-rollback": ("./internal/scrape", "^TestPerfScrapeRollback$"),
            "dir-upload-cleanup": ("./internal/models", "^TestPerfDirectoryUploadCleanupScale$"),
            "strm-resync-local-openlist": ("./internal/strm/sync", "^TestPerfStrmResyncLocalOpenList$"),
            "webhook-dedup": ("./internal/strm/sync", "^TestPerfWebhookDedupBurst$"),
            "upload-backoff": ("./internal/transfer", "^TestPerfUploadBackoffScale$"),
        }
        expected_non_db = {
            "memory-cache": ("./internal/db", "^TestPerfMemoryCache$"),
            "cloud-browser": ("./internal/cloud/browser", "^TestPerfCloudBrowser$"),
            "config-runtime": ("./internal/config/runtime", "^TestPerfConfigRuntime$"),
            "v115-rate-limit": ("./internal/cloud/v115/openapi", "^TestPerfV115RateLimit$"),
            "log-stream": ("./internal/logging/stream", "^TestPerfLogStream$"),
            "directory-upload": ("./internal/strm/upload", "^TestPerfDirectoryUpload$"),
            "emby302-cache": ("./internal/proxy/emby302/web", "^TestPerfEmby302Cache$"),
            "tls-reloader": ("./internal/proxy/http", "^TestPerfTLSReloader$"),
            "runtime-gate": ("./internal/web/controllers", "^TestPerfRuntimeGate$"),
            "dir-upload-stability": ("./internal/strm/upload", "^TestPerfDirectoryUploadScanStability$"),
        }
        expected_microbench_packages = (
            "./internal/config/runtime",
            "./internal/helpers",
            "./internal/logging",
            "./internal/medialibrary/client",
            "./internal/proxy/emby302/util/jsons",
            "./internal/strm/sync",
        )
        expected_microbench_benchmarks = (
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
        )

        self.assertEqual(len(run_perf.SCENARIOS), 28)
        db_ids = {k for k, v in run_perf.SCENARIOS.items() if v.kind == "db"}
        non_db_ids = {k for k, v in run_perf.SCENARIOS.items() if v.kind == "non-db"}
        bench_ids = {k for k, v in run_perf.SCENARIOS.items() if v.kind == "bench"}

        self.assertEqual(db_ids, set(expected_db))
        self.assertEqual(non_db_ids, set(expected_non_db))
        self.assertEqual(bench_ids, {"microbench"})

        for sid, (pkg, pat) in {**expected_db, **expected_non_db}.items():
            spec = run_perf.SCENARIOS[sid]
            self.assertEqual(spec.package, pkg, sid)
            self.assertEqual(spec.test_pattern, pat, sid)

        self.assertEqual(run_perf.SCENARIOS["emby-sync"].optional_envs, ("QMS_BENCH_EMBY_ID_MODE=numeric|guid",))
        self.assertEqual(run_perf.SCENARIOS["emby-webhook"].optional_envs, ("QMS_BENCH_EMBY_WEBHOOK_EVENTS=<N>",))
        self.assertEqual(run_perf.SCENARIOS["backup-restore"].optional_envs, ("QMS_BENCH_BACKUP_NATIVE_RESTORE=1",))
        self.assertEqual(run_perf.SCENARIOS["scrape"].optional_envs, ("QMS_BENCH_SCRAPE_THREADS=4|8",))
        self.assertEqual(run_perf.SCENARIOS["strm-pipeline"].optional_envs, ("QMS_BENCH_STRM_WORKERS=1|2|4",))
        self.assertEqual(run_perf.SCENARIOS["strm-resync-local-openlist"].optional_envs, ("QMS_BENCH_RESYNC_FILES=<N>",))
        self.assertEqual(
            run_perf.SCENARIOS["webhook-dedup"].optional_envs,
            ("QMS_BENCH_WEBHOOK_WORKERS=<N>", "QMS_BENCH_WEBHOOK_OPS=<N>"),
        )
        self.assertEqual(run_perf.SCENARIOS["dir-upload-stability"].optional_envs, ("QMS_BENCH_STABILITY_FILES=<N>",))

        microbench = run_perf.SCENARIOS["microbench"]
        self.assertEqual(microbench.packages, expected_microbench_packages)
        self.assertEqual(microbench.benchmarks, expected_microbench_benchmarks)

    def test_builtin_suites(self):
        self.assertEqual(run_perf.SUITES["quick"], ("config-runtime", "v115-rate-limit", "microbench"))
        self.assertEqual(
            run_perf.SUITES["core"],
            (
                "db-pool",
                "position-cache",
                "emby-webhook",
                "backup-restore",
                "config-runtime",
                "v115-rate-limit",
                "microbench",
            ),
        )
        self.assertEqual(
            run_perf.SUITES["non-db"],
            (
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
        )
        self.assertEqual(
            run_perf.SUITES["db"],
            (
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
        )
        self.assertEqual(run_perf.SUITES["microbench"], ("microbench",))
        self.assertEqual(len(run_perf.SUITES["all"]), 28)
        self.assertEqual(set(run_perf.SUITES["all"]), set(run_perf.SCENARIOS))


class PerfRunnerCLITest(unittest.TestCase):
    def test_cli_list_and_dry_run_subprocesses(self):
        list_proc = subprocess.run(
            [sys.executable, str(SCRIPT_PATH), "--list"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=10,
        )
        self.assertEqual(list_proc.returncode, 0, list_proc.stderr)
        for token in (
            "db-pool",
            "scrape",
            "strm-pipeline",
            "database-cleanup",
            "scrape-rollback",
            "dir-upload-cleanup",
            "strm-resync-local-openlist",
            "webhook-dedup",
            "upload-backoff",
            "memory-cache",
            "emby302-cache",
            "tls-reloader",
            "runtime-gate",
            "dir-upload-stability",
            "microbench",
            "QMS_BENCH_EMBY_ID_MODE=numeric|guid",
            "QMS_BENCH_EMBY_WEBHOOK_EVENTS=<N>",
            "QMS_BENCH_BACKUP_NATIVE_RESTORE=1",
            "QMS_BENCH_SCRAPE_THREADS=4|8",
            "QMS_BENCH_STRM_WORKERS=1|2|4",
            "QMS_BENCH_RESYNC_FILES=<N>",
            "QMS_BENCH_WEBHOOK_WORKERS=<N>",
            "QMS_BENCH_WEBHOOK_OPS=<N>",
            "QMS_BENCH_STABILITY_FILES=<N>",
            "quick",
            "core",
            "non-db",
            "db",
            "microbench",
            "all",
        ):
            self.assertIn(token, list_proc.stdout)

        dry_proc = subprocess.run(
            [sys.executable, str(SCRIPT_PATH), "--suite", "quick", "--dry-run"],
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=10,
        )
        self.assertEqual(dry_proc.returncode, 0, dry_proc.stderr)
        self.assertIn("^TestPerfConfigRuntime$", dry_proc.stdout)
        self.assertIn("^TestPerfV115RateLimit$", dry_proc.stdout)
        self.assertIn("-bench=.", dry_proc.stdout)
        self.assertIn("-benchmem", dry_proc.stdout)

        new_dry_proc = subprocess.run(
            [
                sys.executable,
                str(SCRIPT_PATH),
                "--scenarios",
                "scrape-rollback,dir-upload-cleanup,dir-upload-stability,strm-resync-local-openlist,webhook-dedup,upload-backoff",
                "--engines",
                "sqlite,pg18",
                "--dry-run",
            ],
            capture_output=True,
            text=True,
            encoding="utf-8",
            timeout=10,
        )
        self.assertEqual(new_dry_proc.returncode, 0, new_dry_proc.stderr)
        for token in (
            "^TestPerfScrapeRollback$",
            "^TestPerfDirectoryUploadCleanupScale$",
            "^TestPerfDirectoryUploadScanStability$",
            "^TestPerfStrmResyncLocalOpenList$",
            "^TestPerfWebhookDedupBurst$",
            "^TestPerfUploadBackoffScale$",
            "dir-upload-stability (default)",
            "QMS_BENCH_ENGINE=sqlite",
            "QMS_BENCH_ENGINE=pg18",
        ):
            self.assertIn(token, new_dry_proc.stdout)

    def test_command_plan_construction_and_redaction(self):
        steps = run_perf.build_execution_plan(
            scenario_ids=run_perf.parse_scenarios("DB-POOL, config-runtime, Microbench, db-pool"),
            engines=run_perf.parse_engines("sqlite,PG18"),
            warmup=1,
            rounds=2,
            timeout="15m",
            bench_count=4,
            bench_cpu="1,4",
            check_compile=True,
        )
        # 2 compile checks + db-pool sqlite (1+2) + db-pool pg18 (1+2) + config-runtime default (1+2) + microbench (1) = 12 steps
        self.assertEqual(len(steps), 12)
        self.assertEqual([s.phase for s in steps[:2]], ["check-compile", "check-compile"])
        self.assertEqual(steps[0].cmd, ["go", "vet", "-tags=perf", "./..."])
        self.assertEqual(steps[1].cmd, ["go", "test", "-tags=perf", "-run", "^$", "./..."])

        db_pool_sqlite_round = steps[3]
        self.assertEqual(db_pool_sqlite_round.scenario, "db-pool")
        self.assertEqual(db_pool_sqlite_round.variant, "sqlite")
        self.assertEqual(db_pool_sqlite_round.env_overrides, {"QMS_BENCH_ENGINE": "sqlite"})
        self.assertEqual(
            db_pool_sqlite_round.cmd,
            ["go", "test", "-v", "-count=1", "-tags=perf", "-timeout=15m", "-run", "^TestPerfDBPool$", "./internal/database/migration"],
        )

        db_pool_pg18_round = steps[6]
        self.assertEqual(db_pool_pg18_round.variant, "pg18")
        self.assertEqual(db_pool_pg18_round.env_overrides, {"QMS_BENCH_ENGINE": "pg18"})
        rendered = run_perf.format_dry_run_step(db_pool_pg18_round, has_pg_dsn=True)
        self.assertIn("QMS_BENCH_PG_ADMIN_DSN=<redacted>", rendered)

        config_runtime_round = steps[9]
        self.assertEqual(config_runtime_round.scenario, "config-runtime")
        self.assertEqual(config_runtime_round.variant, "default")
        self.assertEqual(config_runtime_round.env_overrides, {})

        microbench_step = steps[11]
        self.assertEqual(microbench_step.phase, "bench")
        self.assertEqual(
            microbench_step.cmd[:8],
            ["go", "test", "-run", "^$", "-bench=.", "-benchmem", "-count=4", "-cpu=1,4"],
        )
        self.assertEqual(microbench_step.cmd[8], "-timeout=15m")
        self.assertEqual(tuple(microbench_step.cmd[9:]), run_perf.SCENARIOS["microbench"].packages)

    def test_invalid_cli_arguments_rejected(self):
        for bad_args in (
            [],
            ["--suite", "unknown"],
            ["--suite", "b8"],
            ["--scenarios", "unknown-scenario"],
            ["--scenarios", "A1"],
            ["--scenarios", ""],
            ["--suite", "quick", "--scenarios", "config-runtime"],
            ["--suite", "quick", "--engines", "mysql"],
            ["--suite", "quick", "--engines", ""],
            ["--suite", "quick", "--warmup", "-1"],
            ["--suite", "quick", "--rounds", "0"],
            ["--suite", "quick", "--bench-count", "0"],
            ["--suite", "quick", "--bench-cpu", "0,4"],
            ["--suite", "quick", "--bench-cpu", ""],
            ["--suite", "quick", "--timeout", "10 m"],
        ):
            with self.subTest(bad_args=bad_args):
                with contextlib.redirect_stderr(io.StringIO()):
                    with self.assertRaises(SystemExit) as ctx:
                        run_perf.main(bad_args)
                self.assertNotEqual(ctx.exception.code, 0)

    def test_check_compile_runs_vet_and_zero_exec_test(self):
        tmp = tempfile.TemporaryDirectory(prefix="qms-perf-compile-")
        self.addCleanup(tmp.cleanup)
        backend_dir = Path(tmp.name) / "backend"
        backend_dir.mkdir()

        seen_cmds: list[list[str]] = []

        def fake_run(cmd, cwd):
            seen_cmds.append(cmd)
            self.assertEqual(cwd, str(backend_dir))
            return mock.Mock(returncode=0)

        with mock.patch.object(run_perf.subprocess, "run", side_effect=fake_run):
            rc = run_perf.main(["--check-compile"], backend_dir=backend_dir)

        self.assertEqual(rc, 0)
        self.assertEqual(
            seen_cmds,
            [
                ["go", "vet", "-tags=perf", "./..."],
                ["go", "test", "-tags=perf", "-run", "^$", "./..."],
            ],
        )


class PerfResultParsingAndAggregationTest(unittest.TestCase):
    def test_parse_perf_results_with_go_test_log_prefix_and_variants(self):
        stdout = "\n".join(
            [
                "=== RUN   TestPerfEmbySync",
                '    emby_sync_perf_test.go:88: PERF_RESULT:{"scenario":"emby-sync","variant":"numeric","duration_ms":1020.5,"throughput":19600,"p50":12.3,"p95":25.4,"p99":41.0,"error_count":0}',
                'PERF_RESULT:{"scenario":"emby-sync","variant":"guid","metrics":{"duration_ms":1100.0,"ops_per_sec":18100,"p50_ms":13.1,"p95_ms":27.2,"p99_ms":44.5,"errors":1}}',
                "--- PASS: TestPerfEmbySync (2.12s)",
            ]
        )
        parsed = run_perf.parse_perf_results(stdout, default_scenario="emby-sync", default_variant="sqlite", engine="sqlite")
        self.assertEqual(len(parsed), 2)
        self.assertEqual(parsed[0]["scenario"], "emby-sync")
        self.assertEqual(parsed[0]["variant"], "sqlite:numeric")
        self.assertEqual(parsed[0]["metrics"]["duration_ms"], 1020.5)
        self.assertEqual(parsed[0]["metrics"]["error_count"], 0)
        self.assertEqual(parsed[1]["variant"], "sqlite:guid")
        self.assertEqual(parsed[1]["metrics"]["throughput"], 18100)
        self.assertEqual(parsed[1]["metrics"]["p50"], 13.1)
        self.assertEqual(parsed[1]["metrics"]["error_count"], 1)

    def test_parse_perftest_round_result_nested_schema(self):
        stdout = "\n".join(
            [
                'PERF_RESULT:{"scenario":"db-pool-sub","variant":"v75-sqlite","duration_ms":210.5,"throughput":4750.5,"throughput_unit":"ops/s","latency_ms":{"count":1000,"min_ms":0.2,"p50_ms":1.8,"p95_ms":4.2,"p99_ms":8.9,"max_ms":15.1,"mean_ms":2.1},"errors":{"total_ops":1000,"success_ops":998,"error_count":2,"error_rate_pct":0.2}}',
                'PERF_RESULT:{"scenario":"db-pool-sub","variant":"v75-pg18","duration_ms":140.0,"throughput":7142.8,"throughput_unit":"ops/s","latency_ms":{"p50_ms":0.9,"p95_ms":2.3,"p99_ms":4.7},"errors":{"error_count":0}}',
            ]
        )
        sq = run_perf.parse_perf_results(stdout.splitlines()[0], default_scenario="db-pool", default_variant="sqlite", engine="sqlite")
        pg = run_perf.parse_perf_results(stdout.splitlines()[1], default_scenario="db-pool", default_variant="pg18", engine="pg18")
        self.assertEqual(sq[0]["scenario"], "db-pool-sub")
        self.assertEqual(sq[0]["variant"], "v75-sqlite")
        self.assertEqual(sq[0]["metrics"], {
            "duration_ms": 210.5,
            "throughput": 4750.5,
            "p50": 1.8,
            "p95": 4.2,
            "p99": 8.9,
            "error_count": 2,
        })
        self.assertEqual(pg[0]["variant"], "v75-pg18")
        self.assertEqual(pg[0]["metrics"]["p99"], 4.7)
        self.assertEqual(pg[0]["metrics"]["error_count"], 0)

    def test_parse_perf_results_rejects_malformed_json(self):
        with self.assertRaises(ValueError):
            run_perf.parse_perf_results("    db_pool_perf_test.go:10: PERF_RESULT:{not-json}", "db-pool", "sqlite", "sqlite")

    def test_parse_go_benchmarks_handles_custom_metrics_like_zip_dir(self):
        stdout = "\n".join(
            [
                "pkg: qmediasync/internal/helpers",
                "BenchmarkZipDir/rows=100-12   1   1646400 ns/op   18.98 MB/s   2068 archive-B   1193400 B/op   72 allocs/op",
                "BenchmarkZipDir/rows=100-12   2   1600000 ns/op   19.50 MB/s   2068 archive-B   1193200 B/op   70 allocs/op",
                "BenchmarkZipDir/rows=10000-12   1   85000000 ns/op   36.75 MB/s   140210 archive-B   94500000 B/op   1240 allocs/op",
                "BenchmarkCustomOrder-8   100   12.5 ns/op   42 custom-metric   256 B/op   3 allocs/op   1.25e+02 extra-unit",
                "BenchmarkZipDir 10 malformed debug line",
            ]
        )
        samples = run_perf.parse_go_benchmarks(stdout)
        self.assertEqual(len(samples), 4)

        first = samples[0]
        self.assertEqual(first["package"], "qmediasync/internal/helpers")
        self.assertEqual(first["name"], "BenchmarkZipDir/rows=100-12")
        self.assertEqual(first["iterations"], 1)
        self.assertEqual(first["ns_per_op"], 1646400.0)
        self.assertEqual(first["mb_per_s"], 18.98)
        self.assertEqual(first["bytes_per_op"], 1193400)
        self.assertEqual(first["allocs_per_op"], 72)

        large = samples[2]
        self.assertEqual(large["name"], "BenchmarkZipDir/rows=10000-12")
        self.assertEqual(large["ns_per_op"], 85000000.0)
        self.assertEqual(large["mb_per_s"], 36.75)
        self.assertEqual(large["bytes_per_op"], 94500000)
        self.assertEqual(large["allocs_per_op"], 1240)

        custom = samples[3]
        self.assertEqual(custom["name"], "BenchmarkCustomOrder-8")
        self.assertEqual(custom["ns_per_op"], 12.5)
        self.assertIsNone(custom["mb_per_s"])
        self.assertEqual(custom["bytes_per_op"], 256)
        self.assertEqual(custom["allocs_per_op"], 3)

        medians = run_perf.aggregate_benchmarks(samples)
        self.assertEqual(medians[0]["name"], "BenchmarkZipDir/rows=100-12")
        self.assertEqual(medians[0]["medians"]["bytes_per_op"], 1193300)
        self.assertEqual(medians[0]["medians"]["allocs_per_op"], 71)

    def test_aggregate_medians_excludes_warmup_and_writes_reports(self):
        tmp = tempfile.TemporaryDirectory(prefix="qms-perf-test-")
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        backend_dir = root / "backend"
        backend_dir.mkdir()
        out_dir = root / "out"

        calls: list[tuple[list[str], dict[str, str]]] = []
        db_pool_sqlite_rounds = [
            '    db_pool_perf_test.go:10: PERF_RESULT:{"scenario":"db-pool","variant":"sqlite","duration_ms":999,"throughput":10,"p50":99,"p95":99,"p99":99,"error_count":0}\n',  # warmup (ignored)
            '    db_pool_perf_test.go:10: PERF_RESULT:{"scenario":"db-pool","variant":"sqlite","duration_ms":100,"throughput":1000,"p50":1.0,"p95":2.0,"p99":3.0,"error_count":0}\n',
            '    db_pool_perf_test.go:10: PERF_RESULT:{"scenario":"db-pool","variant":"sqlite","duration_ms":250,"throughput":800,"p50":2.5,"p95":4.0,"p99":6.0,"error_count":0}\n',
            '    db_pool_perf_test.go:10: PERF_RESULT:{"scenario":"db-pool","variant":"sqlite","duration_ms":140,"throughput":900,"p50":1.5,"p95":3.0,"p99":4.5,"error_count":1}\n',
        ]
        microbench_stdout = "\n".join(
            [
                "pkg: qmediasync/internal/config/runtime",
                "BenchmarkStoreCurrent-8   50000000   25.00 ns/op   0 B/op   0 allocs/op",
                "BenchmarkStoreCurrent-8   50000000   23.00 ns/op   0 B/op   0 allocs/op",
                "BenchmarkStoreCurrent-8   50000000   29.00 ns/op   0 B/op   0 allocs/op",
            ]
        )

        db_pool_idx = 0

        def fake_run(cmd, cwd, env, capture_output, text, encoding, errors):
            nonlocal db_pool_idx
            calls.append((cmd, env))
            if "./internal/database/migration" in cmd:
                stdout = db_pool_sqlite_rounds[db_pool_idx]
                db_pool_idx += 1
            else:
                stdout = microbench_stdout
            return mock.Mock(returncode=0, stdout=stdout, stderr="")

        with mock.patch.object(run_perf.subprocess, "run", side_effect=fake_run):
            rc = run_perf.main(
                [
                    "--scenarios",
                    "db-pool,microbench",
                    "--engines",
                    "sqlite",
                    "--pg-admin-dsn",
                    "postgres://fixture:secret@127.0.0.1:5432/postgres",
                    "--warmup",
                    "1",
                    "--rounds",
                    "3",
                    "--output-dir",
                    str(out_dir),
                ],
                backend_dir=backend_dir,
            )

        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 5)  # 1 warmup + 3 formal rounds for db-pool + 1 microbench run
        for _, env in calls:
            self.assertEqual(env["QMS_BENCH_PG_ADMIN_DSN"], "postgres://fixture:secret@127.0.0.1:5432/postgres")
        self.assertEqual(calls[0][1]["QMS_BENCH_ENGINE"], "sqlite")

        summary = json.loads((out_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(len(summary["results"]), 1)
        row = summary["results"][0]
        self.assertEqual(row["scenario"], "db-pool")
        self.assertEqual(row["variant"], "sqlite")
        self.assertEqual(row["passed_rounds"], 3)
        self.assertEqual(row["failed_rounds"], 0)
        # Warmup 999 must be excluded; median of [100, 250, 140] is 140.0
        self.assertEqual(row["medians"]["duration_ms"], 140.0)
        self.assertEqual(row["medians"]["throughput"], 900.0)
        self.assertEqual(row["medians"]["p50"], 1.5)
        self.assertEqual(row["medians"]["p95"], 3.0)
        self.assertEqual(row["medians"]["p99"], 4.5)
        self.assertEqual(row["medians"]["error_count"], 0)

        self.assertEqual(len(summary["benchmarks"]), 1)
        bench = summary["benchmarks"][0]
        self.assertEqual(bench["package"], "qmediasync/internal/config/runtime")
        self.assertEqual(bench["name"], "BenchmarkStoreCurrent-8")
        self.assertEqual(bench["medians"]["ns_per_op"], 25.0)

        md_bytes = (out_dir / "summary.md").read_bytes()
        self.assertNotIn(b"\r\n", md_bytes)
        md_text = md_bytes.decode("utf-8")
        self.assertIn("| db-pool | sqlite | db | 3/0 | 140 | 900 | 1.50 | 3 | 4.50 | 0 |", md_text)
        self.assertIn("BenchmarkStoreCurrent-8", md_text)
        self.assertNotIn("secret", md_text)

    def test_failed_round_recorded_and_returns_nonzero(self):
        tmp = tempfile.TemporaryDirectory(prefix="qms-perf-fail-")
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        backend_dir = root / "backend"
        backend_dir.mkdir()
        out_dir = root / "out"

        def fake_run(cmd, cwd, env, capture_output, text, encoding, errors):
            return mock.Mock(returncode=1, stdout="FAIL\n", stderr="boom\n")

        with mock.patch.object(run_perf.subprocess, "run", side_effect=fake_run):
            rc = run_perf.main(
                ["--scenarios", "config-runtime", "--warmup", "0", "--rounds", "1", "--output-dir", str(out_dir)],
                backend_dir=backend_dir,
            )

        self.assertEqual(rc, 1)
        summary = json.loads((out_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(len(summary["failures"]), 1)
        self.assertEqual(summary["results"][0]["failed_rounds"], 1)


if __name__ == "__main__":
    unittest.main()
