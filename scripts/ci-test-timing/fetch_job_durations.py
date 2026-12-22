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

"""Fetches per-job durations for a matrix job (e.g. the `test` job's
nodejs/python/dotnet/go/java legs) across many CI runs, so the trend can be
plotted or bucketed by bucket_by_milestones.py.

This repo's `test` job is a reusable workflow fanned out across languages
(see .github/workflows/test.yml); its jobs show up in a run's job list named
like "test (nodejs, local)", or "main / test / test (nodejs, local)" when the
caller is itself a reusable workflow. --job-regex controls what counts as a
matching job and which part of the name is the "lane".

Example (reproducing the #3992 CI-time investigation):

    ./fetch_job_durations.py --repo pulumi/pulumi-gcp --workflow ci \\
        --since 2026-10-20 --out /tmp/runs.csv

Output is a CSV with one row per matching job per run. Re-run with a later
--since and append (or just re-run with a wider range) to keep a dataset
fresh; the script always starts a fresh file, so merge CSVs with `csv`/`pandas`
or plain `cat`+dedupe if you need to combine ranges.
"""

from __future__ import annotations

import argparse
import csv
import re
import sys
import time

from _ghutil import (
    GhError,
    gh_api_paginated,
    job_name_lane,
    parse_github_timestamp,
    resolve_workflow_id,
)

DEFAULT_JOB_REGEX = r"test \((?P<lane>[\w.-]+),\s*local\)"


def parse_args() -> argparse.Namespace:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--repo", required=True, help='e.g. "pulumi/pulumi-gcp"')
    p.add_argument(
        "--workflow", default="ci", help='workflow name or file stem, default "ci"'
    )
    p.add_argument("--branch", default="main")
    p.add_argument(
        "--event",
        default="push",
        help='e.g. "push", "pull_request"; empty string for any',
    )
    p.add_argument(
        "--since",
        help="only runs created on/after this date (YYYY-MM-DD or full ISO-8601)",
    )
    p.add_argument("--until", help="only runs created on/before this date")
    p.add_argument(
        "--max-runs", type=int, default=None, help="cap the number of runs processed"
    )
    p.add_argument(
        "--job-regex",
        default=DEFAULT_JOB_REGEX,
        help=f"regex with one capture group for the lane name (default matches {DEFAULT_JOB_REGEX!r})",
    )
    p.add_argument("--out", default="-", help="CSV output path, default stdout")
    p.add_argument(
        "--sleep",
        type=float,
        default=0.1,
        help="delay between API calls, be a good citizen",
    )
    return p.parse_args()


def build_created_qualifier(since: str | None, until: str | None) -> str | None:
    if since and until:
        return f"{since}..{until}"
    if since:
        return f">={since}"
    if until:
        return f"<={until}"
    return None


def list_runs(
    repo: str, workflow_id: int, branch: str, event: str, created: str | None
) -> list[dict]:
    extra = []
    if branch:
        extra += ["-f", f"branch={branch}"]
    if event:
        extra += ["-f", f"event={event}"]
    if created:
        extra += ["-f", f"created={created}"]
    return gh_api_paginated(
        f"repos/{repo}/actions/workflows/{workflow_id}/runs",
        ".workflow_runs[]",
        extra_args=extra,
    )


def main() -> int:
    args = parse_args()
    job_pattern = re.compile(args.job_regex)
    workflow_id = resolve_workflow_id(args.repo, args.workflow)
    created = build_created_qualifier(args.since, args.until)
    print(
        f"Listing runs of workflow {args.workflow!r} (id {workflow_id}) in {args.repo}...",
        file=sys.stderr,
    )
    runs = list_runs(args.repo, workflow_id, args.branch, args.event, created)
    runs.sort(key=lambda r: r["created_at"])
    if args.max_runs:
        runs = runs[-args.max_runs :]
    print(f"{len(runs)} runs to inspect.", file=sys.stderr)

    # Deliberately kept open for the life of main() rather than a `with` block,
    # since it's conditionally sys.stdout (which must not be closed early).
    out_fh = sys.stdout if args.out == "-" else open(args.out, "w", newline="")  # noqa: SIM115
    writer = csv.writer(out_fh)
    writer.writerow(
        [
            "run_id",
            "run_created_at",
            "head_sha",
            "job_id",
            "job_name",
            "lane",
            "status",
            "conclusion",
            "started_at",
            "completed_at",
            "duration_seconds",
        ]
    )

    matched_jobs = 0
    skipped_runs = []
    for i, run in enumerate(runs, 1):
        run_id = run["id"]
        print(f"[{i}/{len(runs)}] run {run_id} ({run['created_at']})", file=sys.stderr)
        try:
            jobs = gh_api_paginated(
                f"repos/{args.repo}/actions/runs/{run_id}/jobs", ".jobs[]"
            )
        except GhError as e:
            print(
                f"  skipping run {run_id}, jobs fetch kept failing: {e}",
                file=sys.stderr,
            )
            skipped_runs.append(run_id)
            continue
        for job in jobs:
            lane = job_name_lane(job["name"], job_pattern)
            if lane is None:
                continue
            started_at = job.get("started_at")
            completed_at = job.get("completed_at")
            duration = ""
            if started_at and completed_at:
                try:
                    delta = parse_github_timestamp(
                        completed_at
                    ) - parse_github_timestamp(started_at)
                    duration = f"{delta.total_seconds():.1f}"
                except ValueError:
                    pass
            writer.writerow(
                [
                    run_id,
                    run["created_at"],
                    run["head_sha"],
                    job["id"],
                    job["name"],
                    lane,
                    job.get("status", ""),
                    job.get("conclusion", ""),
                    started_at or "",
                    completed_at or "",
                    duration,
                ]
            )
            matched_jobs += 1
        out_fh.flush()
        time.sleep(args.sleep)

    if out_fh is not sys.stdout:
        out_fh.close()
    print(f"Wrote {matched_jobs} job rows from {len(runs)} runs.", file=sys.stderr)
    if skipped_runs:
        print(
            f"Skipped {len(skipped_runs)} runs after repeated API errors: {skipped_runs}",
            file=sys.stderr,
        )
    return 0


if __name__ == "__main__":
    sys.exit(main())
