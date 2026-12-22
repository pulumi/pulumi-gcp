#!/usr/bin/env python3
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

"""Profiles one `test` job's log to find which individual Go test is the
critical path for that lane, i.e. whether removing/adding a given test would
actually change the lane's wall-clock time.

Why this matters: `integration.ProgramTest` calls `t.Parallel()` internally,
and this repo's Makefile runs `go test -parallel 10`, so a lane's tests mostly
run *concurrently*, not one after another. A lane's wall-clock time is
therefore roughly its single slowest test, not the sum of all its tests.
Summing durations (what fetch_job_durations.py's "sum_of_means" reports) is
the right proxy for aggregate compute cost; it is NOT the right way to predict
whether a given change will make a lane finish sooner. Use this script for
that question.

This parses gotestsum's `--format github-actions` summary lines, which look
like:

    ##[group][32mPASS[0m TestAccLoadbalancer (719.73s)

and reconstructs each test's start offset as (its own completion timestamp -
its own reported duration), relative to the earliest test start in the job.
That only works because the summary line's timestamp is stamped when
gotestsum actually prints the result. Everything a test prints with t.Logf
while it runs (command invocations, "yarn install", "pulumi up", ...) is
buffered by `go test -v` and flushed in one burst when the test finishes, so
every line *inside* a test's block carries that same flush instant rather
than when it really happened -- this script deliberately never reads those
inner timestamps, and you should not try to either (diffing them gives a
near-zero, meaningless number, not a sub-phase duration).

Examples:

    ./profile_test_log.py --repo pulumi/pulumi-gcp --run-id 46891886329 --lane go
    ./profile_test_log.py --repo pulumi/pulumi-gcp --job-id 143517604794
"""

from __future__ import annotations

import argparse
import csv
import re
import sys
from dataclasses import dataclass

from _ghutil import (
    TEST_RESULT_RE,
    gh_api_paginated,
    job_name_lane,
    parse_github_timestamp,
    run_gh,
)

DEFAULT_JOB_REGEX = r"test \((?P<lane>[\w.-]+),\s*local\)"


@dataclass
class TestResult:
    name: str
    verb: str
    start_offset: float
    duration: float

    @property
    def end_offset(self) -> float:
        return self.start_offset + self.duration


def parse_args() -> argparse.Namespace:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--repo", required=True)
    p.add_argument("--job-id", type=int, help="job id to profile directly")
    p.add_argument(
        "--run-id", type=int, help="resolve the job from this run id + --lane"
    )
    p.add_argument("--lane", help="lane to pick when using --run-id, e.g. 'go'")
    p.add_argument("--job-regex", default=DEFAULT_JOB_REGEX)
    p.add_argument("--csv-out", help="also write the per-test table to this CSV path")
    return p.parse_args()


def resolve_job_id(repo: str, run_id: int, lane: str, job_regex: str) -> int:
    pattern = re.compile(job_regex)
    jobs = gh_api_paginated(f"repos/{repo}/actions/runs/{run_id}/jobs", ".jobs[]")
    for job in jobs:
        if job_name_lane(job["name"], pattern) == lane:
            return int(job["id"])
    available = sorted({job_name_lane(j["name"], pattern) for j in jobs} - {None})
    raise SystemExit(
        f"no job matching lane {lane!r} in run {run_id}; lanes present: {available}"
    )


def fetch_log(repo: str, job_id: int) -> str:
    return run_gh(["api", f"repos/{repo}/actions/jobs/{job_id}/logs"])


def parse_results(log_text: str) -> list[TestResult]:
    parsed = []
    for m in TEST_RESULT_RE.finditer(log_text):
        seconds = float(m.group("seconds"))
        if seconds <= 0:
            continue  # skip 0.00s PASS/SKIP noise from table-driven unit tests
        end_ts = parse_github_timestamp(m.group("ts"))
        parsed.append((m.group("name"), m.group("verb"), end_ts, seconds))
    if not parsed:
        return []
    t0 = min(end_ts.timestamp() - seconds for _, _, end_ts, seconds in parsed)
    results = [
        TestResult(
            name=name,
            verb=verb,
            start_offset=end_ts.timestamp() - seconds - t0,
            duration=seconds,
        )
        for name, verb, end_ts, seconds in parsed
    ]
    results.sort(key=lambda r: r.end_offset)
    return results


def main() -> int:
    args = parse_args()
    if args.job_id:
        job_id = args.job_id
    elif args.run_id and args.lane:
        job_id = resolve_job_id(args.repo, args.run_id, args.lane, args.job_regex)
    else:
        raise SystemExit("pass either --job-id, or both --run-id and --lane")

    log_text = fetch_log(args.repo, job_id)
    results = parse_results(log_text)
    if not results:
        print(
            "no test result lines found -- wrong job, or it didn't use gotestsum's github-actions format"
        )
        return 1

    span = results[-1].end_offset
    print(
        f"{len(results)} tests with a non-zero duration; test-phase span = {span:.1f}s ({span / 60:.1f}m)"
    )
    print(
        "(span is from the first test's reconstructed start to the last test's finish; it excludes "
        "checkout/mise/SDK-build overhead before the first test starts -- see the job's own duration "
        "from fetch_job_durations.py for that)\n"
    )
    print(f"{'test':45s} {'start':>8s} {'dur':>8s} {'end':>8s}")
    for r in results:
        marker = "  <== critical path" if abs(r.end_offset - span) < 0.05 else ""
        print(
            f"{r.name:45s} {r.start_offset:7.1f}s {r.duration:7.1f}s {r.end_offset:7.1f}s{marker}"
        )

    if args.csv_out:
        with open(args.csv_out, "w", newline="") as fh:
            writer = csv.writer(fh)
            writer.writerow(
                [
                    "name",
                    "verb",
                    "start_offset_seconds",
                    "duration_seconds",
                    "end_offset_seconds",
                ]
            )
            for r in results:
                writer.writerow(
                    [
                        r.name,
                        r.verb,
                        f"{r.start_offset:.2f}",
                        f"{r.duration:.2f}",
                        f"{r.end_offset:.2f}",
                    ]
                )
        print(f"\nWrote {args.csv_out}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
