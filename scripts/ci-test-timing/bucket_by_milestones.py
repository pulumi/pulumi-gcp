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

"""Buckets the CSV from fetch_job_durations.py into time-ordered "regimes"
separated by milestones (e.g. PR merges), and prints before/after duration
stats per lane per regime.

A milestone is `label=value`, where value is either a timestamp or a git
ref/SHA (resolved to its commit time via local `git log`, or the GitHub API
with --repo if that fails, e.g. because you're not running this from inside
the repo clone). Runs created before the first milestone fall in "R0"; runs
between milestone i and i+1 fall in "R(i+1)"; runs after the last milestone
fall in the final regime.

Two "total" rows are printed for each regime, because they answer different
questions and can move in opposite directions when work shifts between lanes
that run in parallel (as happened in pulumi-gcp#3992 -- see README.md):

  - sum_of_means: total compute across all lanes. A proxy for aggregate CI
    cost/runner-minutes, since the lanes are independent jobs.
  - max_of_means: the slowest lane. Since matrix lanes run in parallel, this
    -- not the sum -- is what actually gates how long the stage takes
    end-to-end.

Example (reproducing the #3992 CI-time investigation; see README.md for the
full milestone list used there):

    ./bucket_by_milestones.py /tmp/runs.csv \\
        --milestone "baseline=2026-11-05T16:59:31Z" \\
        --milestone "4213=2026-11-11T10:28:27Z" \\
        --milestone "4322=2026-12-02T13:28:37Z"
"""

from __future__ import annotations

import argparse
import csv
import json
import statistics
import sys
from dataclasses import dataclass
from datetime import datetime

from _ghutil import looks_like_timestamp, parse_github_timestamp, resolve_ref_timestamp


@dataclass
class Milestone:
    label: str
    at: datetime


@dataclass
class Row:
    run_created_at: datetime
    lane: str
    duration_seconds: float


def parse_args() -> argparse.Namespace:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("csv_path", help="output of fetch_job_durations.py")
    p.add_argument(
        "--milestone",
        action="append",
        default=[],
        metavar="LABEL=VALUE",
        help="repeatable; VALUE is a timestamp or a git ref/SHA",
    )
    p.add_argument(
        "--repo",
        help="used to resolve git-ref milestones via the API if local git can't",
    )
    p.add_argument(
        "--lanes", help="comma-separated display order, default: first-seen order"
    )
    p.add_argument("--json-out", help="also write the regime/lane stats as JSON")
    return p.parse_args()


def resolve_milestones(raw: list[str], repo: str | None) -> list[Milestone]:
    milestones = []
    for item in raw:
        if "=" not in item:
            raise SystemExit(f"--milestone must be LABEL=VALUE, got {item!r}")
        label, value = item.split("=", 1)
        if looks_like_timestamp(value):
            at = parse_github_timestamp(value if "T" in value else f"{value}T00:00:00Z")
        else:
            at = resolve_ref_timestamp(value, repo=repo)
        milestones.append(Milestone(label=label, at=at))
    milestones.sort(key=lambda m: m.at)
    return milestones


def load_rows(csv_path: str) -> list[Row]:
    rows = []
    with open(csv_path, newline="") as fh:
        for r in csv.DictReader(fh):
            if not r.get("duration_seconds") or r.get("conclusion") != "success":
                continue
            rows.append(
                Row(
                    run_created_at=parse_github_timestamp(r["run_created_at"]),
                    lane=r["lane"],
                    duration_seconds=float(r["duration_seconds"]),
                )
            )
    return rows


def regime_index(at: datetime, milestones: list[Milestone]) -> int:
    idx = 0
    for m in milestones:
        if at >= m.at:
            idx += 1
        else:
            break
    return idx


def regime_label(i: int, milestones: list[Milestone]) -> str:
    if not milestones:
        return "R0 (all runs)"
    if i == 0:
        return f"R0 before {milestones[0].label}"
    if i == len(milestones):
        return f"R{i} after {milestones[-1].label}"
    return f"R{i} after {milestones[i - 1].label} / before {milestones[i].label}"


def fmt_minutes(seconds: float) -> str:
    return f"{seconds / 60:.1f}m"


def main() -> int:
    args = parse_args()
    milestones = resolve_milestones(args.milestone, args.repo)
    rows = load_rows(args.csv_path)
    if not rows:
        print("no successful rows found in the CSV", file=sys.stderr)
        return 1

    lanes = (
        args.lanes.split(",")
        if args.lanes
        else list(dict.fromkeys(r.lane for r in rows))
    )

    # regime -> lane -> [durations]
    buckets: dict[int, dict[str, list[float]]] = {}
    for row in rows:
        idx = regime_index(row.run_created_at, milestones)
        buckets.setdefault(idx, {}).setdefault(row.lane, []).append(
            row.duration_seconds
        )

    json_summary: dict = {}
    baseline_sum = baseline_max = None
    baseline_label = ""
    for idx in sorted(buckets):
        label = regime_label(idx, milestones)
        print(f"\n{label}")
        lane_means = {}
        for lane in lanes:
            durations = sorted(buckets[idx].get(lane, []))
            if not durations:
                continue
            mean = statistics.mean(durations)
            lane_means[lane] = mean
            print(
                f"  {lane:10s} n={len(durations):3d}  mean={fmt_minutes(mean):>7s}  "
                f"median={fmt_minutes(statistics.median(durations)):>7s}  "
                f"range=[{fmt_minutes(min(durations))}-{fmt_minutes(max(durations))}]"
            )
        sum_of_means = sum(lane_means.values())
        max_lane, max_of_means = max(lane_means.items(), key=lambda kv: kv[1])
        if baseline_sum is None:
            baseline_sum, baseline_max, baseline_label = (
                sum_of_means,
                max_of_means,
                label,
            )
        print(
            f"  -> sum_of_means (aggregate compute) = {fmt_minutes(sum_of_means)}"
            f"  ({sum_of_means - baseline_sum:+.1f}s vs {baseline_label})"
        )
        print(
            f"  -> max_of_means (critical path, lane={max_lane}) = {fmt_minutes(max_of_means)}"
            f"  ({max_of_means - baseline_max:+.1f}s vs {baseline_label})"
        )
        json_summary[label] = {
            "lane_means_seconds": lane_means,
            "sum_of_means_seconds": sum_of_means,
            "max_of_means_seconds": max_of_means,
            "max_lane": max_lane,
        }

    if args.json_out:
        with open(args.json_out, "w") as fh:
            json.dump(json_summary, fh, indent=2)
        print(f"\nWrote {args.json_out}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
