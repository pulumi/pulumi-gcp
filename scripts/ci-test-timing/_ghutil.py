# Copyright 2016-2026, Pulumi Corporation.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Shared helpers for the scripts/ci-test-timing/ tools.

Everything here goes through the `gh` CLI (https://cli.github.com/) instead of
talking to the GitHub API directly, so the scripts work with whatever `gh auth
login` session is already on the machine and need no extra Python
dependencies (stdlib only).

Prerequisite: `gh` installed and authenticated with access to the target repo.
"""

from __future__ import annotations

import json
import re
import subprocess
import sys
import time
from collections.abc import Iterable
from datetime import UTC, datetime
from typing import Any


class GhError(RuntimeError):
    """Raised when the `gh` CLI exits non-zero after retries."""


def run_gh(args: list[str], retries: int = 4, backoff_seconds: float = 2.0) -> str:
    """Runs `gh <args>` and returns stdout, raising GhError if it never
    succeeds. The Actions API occasionally answers large/paginated requests
    with a transient 502/503; retry with linear backoff before giving up
    rather than aborting a long fetch over one blip.
    """
    last_err = ""
    for attempt in range(1, retries + 1):
        proc = subprocess.run(
            ["gh", *args], capture_output=True, text=True, check=False
        )
        if proc.returncode == 0:
            return proc.stdout
        last_err = proc.stderr.strip()
        if attempt < retries:
            print(
                f"  (retry {attempt}/{retries - 1} after: {last_err or proc.returncode})",
                file=sys.stderr,
            )
            time.sleep(backoff_seconds * attempt)
    raise GhError(
        f"gh {' '.join(args)} failed after {retries} attempts (exit {proc.returncode}): {last_err}"
    )


def gh_json(args: list[str]) -> Any:
    """Runs `gh <args>` and parses stdout as JSON."""
    return json.loads(run_gh(args))


def gh_api_paginated(path: str, jq: str, extra_args: Iterable[str] = ()) -> list[Any]:
    """Runs `gh api --paginate <path> --jq <jq>` and returns the flattened results.

    Use a `jq` filter that emits one JSON value (object or array) per page,
    e.g. `.workflow_runs[]` or `.jobs`. `--paginate` concatenates each page's
    filtered output back to back on stdout; this decodes that stream of
    values regardless of whether each one is an object or an array.

    Always forces --method GET: `gh api` otherwise infers POST as soon as any
    -f/-F query parameter is present (e.g. the branch/event/created filters in
    fetch_job_durations.py), which 404s against these list endpoints.
    """
    out = run_gh(
        ["api", "--method", "GET", "--paginate", path, "--jq", jq, *extra_args]
    )
    out = out.strip()
    if not out:
        return []
    decoder = json.JSONDecoder()
    items: list[Any] = []
    idx = 0
    while idx < len(out):
        obj, end = decoder.raw_decode(out, idx)
        items.extend(obj) if isinstance(obj, list) else items.append(obj)
        idx = end
        while idx < len(out) and out[idx] in "\n\r\t ":
            idx += 1
    return items


_TS_WITH_FRACTION_RE = re.compile(r"^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})\.(\d+)Z$")


def parse_github_timestamp(ts: str) -> datetime:
    """Parses an ISO-8601 UTC timestamp as used throughout the GitHub API and
    Actions logs.

    Handles the 7-digit fractional seconds that show up in raw Actions log
    line prefixes (`datetime.strptime("%f")` only accepts up to 6 digits).
    """
    m = _TS_WITH_FRACTION_RE.match(ts)
    if m:
        frac = m.group(2)[:6].ljust(6, "0")
        return datetime.strptime(
            f"{m.group(1)}.{frac}Z", "%Y-%m-%dT%H:%M:%S.%fZ"
        ).replace(tzinfo=UTC)
    if ts.endswith("Z"):
        return datetime.strptime(ts, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=UTC)
    return datetime.fromisoformat(ts)


def resolve_workflow_id(repo: str, workflow: str) -> int:
    """Resolves a workflow name or file path (e.g. "ci" or "ci.yml") to its
    numeric workflow id, as needed by the /actions/workflows/{id}/runs API.
    """
    workflows = gh_api_paginated(f"repos/{repo}/actions/workflows", ".workflows[]")
    normalized = workflow.removesuffix(".yml").removesuffix(".yaml")
    for wf in workflows:
        path = wf.get("path", "")
        file_stem = path.rsplit("/", 1)[-1].removesuffix(".yml").removesuffix(".yaml")
        if wf.get("name") == workflow or file_stem == normalized:
            return int(wf["id"])
    raise GhError(f"no workflow named or pathed {workflow!r} found in {repo}")


def resolve_ref_timestamp(ref: str, repo: str | None = None) -> datetime:
    """Resolves a git ref/SHA to its commit timestamp.

    Tries a local `git log` first (works when run inside a clone that has the
    ref), then falls back to the GitHub API via `gh` (works from anywhere,
    given `--repo`).
    """
    proc = subprocess.run(
        ["git", "log", "-1", "--format=%cI", ref],
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode == 0 and proc.stdout.strip():
        return parse_github_timestamp(proc.stdout.strip())
    if repo is None:
        raise GhError(
            f"could not resolve {ref!r} with local git and no --repo given for the API fallback"
        )
    commit = gh_json(
        ["api", f"repos/{repo}/commits/{ref}", "--jq", ".commit.committer.date"]
    )
    return parse_github_timestamp(commit)


def looks_like_timestamp(value: str) -> bool:
    return bool(re.match(r"^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2})?)?", value))


# Matches one gotestsum `--format github-actions` test result line, e.g.:
#   2026-11-05T01:03:43.7193024Z ##[group][32mPASS[0m TestAccLoadbalancer (719.73s)
# The ANSI color code between the two `\x1b[0m` resets varies by verb (32=green
# PASS, 31=red FAIL, 33=yellow SKIP); the non-greedy `.*?` skips over it
# without caring which one it is.
#
# IMPORTANT: this is the *only* timestamp in a test's log block that is
# trustworthy. Everything printed with `t.Logf` from inside a test (command
# invocations, "yarn install", "pulumi up", ...) is buffered by `go test -v`
# and only flushed to the log stream in one burst when the test finishes, so
# every line inside a test's block gets stamped with that same flush instant
# rather than the time it actually happened. Do not use those timestamps to
# infer sub-phase durations (e.g. "how long did the dependency install take");
# diff them and you will get a near-zero, meaningless number. See
# profile_test_log.py, which relies only on this top-level result line.
TEST_RESULT_RE = re.compile(
    r"(?P<ts>\S+Z) ##\[group\].*?(?P<verb>PASS|FAIL|SKIP)\x1b\[0m (?P<name>\S+) \((?P<seconds>[0-9.]+)s\)"
)


def job_name_lane(job_name: str, pattern: re.Pattern[str]) -> str | None:
    """Extracts the matrix "lane" (e.g. the language) from a job name like
    `test (nodejs, local)` or `main / test / test (go, local)`, using a regex
    with one capture group for the lane. Returns None if it doesn't match.
    """
    m = pattern.search(job_name)
    return m.group(1) if m else None
