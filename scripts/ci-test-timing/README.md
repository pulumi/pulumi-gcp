# CI test timing

Three small, composable scripts for answering "did this change actually make
CI faster, and by how much?" from real GitHub Actions history, plus a
worked example reproducing the analysis done for
[#3992](https://github.com/pulumi/pulumi-gcp/issues/3992) (migrating
`examples/` tests off `integration.ProgramTest` to YAML/`providertest`).

They were written because that epic's PRs kept getting "how much time are we
saving here?" questions ([#4185](https://github.com/pulumi/pulumi-gcp/pull/4185#discussion_r4426133622))
that were answered by hand each time. These make the answer reproducible.

## Prerequisites

- [`gh`](https://cli.github.com/), authenticated against the target repo
  (`gh auth status`). Everything here shells out to it instead of talking to
  the GitHub API directly, so it reuses whatever auth you already have.
- Python 3.9+, standard library only. Nothing to `pip install`.

## The scripts

### `fetch_job_durations.py`

Pulls per-job durations for a matrix job (this repo's `test` job fans out
into `test (nodejs, local)`, `test (go, local)`, etc., see
`.github/workflows/test.yml`) across many CI runs, and writes one CSV row per
matching job per run.

```shell
./fetch_job_durations.py --repo pulumi/pulumi-gcp --workflow ci \
    --since 2026-10-20 --out /tmp/runs.csv
```

`--job-regex` controls what counts as a matching job and which part of the
name is the "lane" (the capture group); the default matches this repo's
`test (<language>, local)` shape, which most `pulumi/ci-mgmt`-based providers
share. Point it at a different workflow/job pattern to reuse this for other
repos or other matrix jobs entirely.

### `bucket_by_milestones.py`

Reads that CSV and buckets runs into regimes separated by milestones (PR
merges, typically), then prints before/after stats per lane:

```shell
./bucket_by_milestones.py /tmp/runs.csv \
    --milestone "4185=2026-11-05T16:59:31Z" \
    --milestone "4322=2026-12-02T13:28:37Z"
```

A milestone's value is a timestamp or a git ref/SHA (resolved to its commit
time via local `git log`, falling back to the API with `--repo` if you're not
running this from inside the clone).

It prints two different "totals" per regime, because they can move in
opposite directions and answer different questions:

- **`sum_of_means`** — total duration across all lanes. A proxy for aggregate
  CI compute cost, since the lanes are independent jobs.
- **`max_of_means`** — the slowest lane's duration. Since matrix lanes run in
  *parallel*, this is what actually gates how long the stage takes
  end-to-end, not the sum.

### `profile_test_log.py`

Given one job, parses its raw log for gotestsum's per-test result lines and
tells you which individual Go test is that lane's critical path:

```shell
./profile_test_log.py --repo pulumi/pulumi-gcp --run-id 46891886329 --lane go
```

## Why `profile_test_log.py` exists: parallelism changes the answer

`integration.ProgramTest` calls `t.Parallel()` internally, and this repo's
`Makefile` runs `go test -parallel 10`. That means a lane's tests mostly run
*concurrently*, not one after another — a lane's wall-clock time is
approximately its single slowest test, not the sum of all its tests.

Concretely, while working on #3992: deleting `TestAccWebserverNode` (a 365s
test) from the `nodejs` lane in #4280 barely changed that lane's CI time,
because `TestAccLoadbalancer` (720s) was still running at the same time and
was still the long pole. Only once `TestAccLoadbalancer` itself was deleted in
#4292 did the lane actually get faster — and its new ceiling became
`TestAccBucket`/`TestBucketUpgrade` (~350-445s), not zero. `sum_of_means`
alone would have suggested both PRs helped equally; they didn't.

So: use `bucket_by_milestones.py`'s `sum_of_means` to see the aggregate
compute trend, but use `profile_test_log.py` (or `max_of_means`, if you trust
the sample size) to answer "will removing/adding this specific test change
how long a developer waits."

## A caveat baked into `profile_test_log.py`: don't trust in-test timestamps

`profile_test_log.py` only ever reads the top-level
`##[group]PASS TestName (XXXs)` summary line that gotestsum prints when a test
finishes. It deliberately does not try to measure sub-phases of a test (e.g.
"how much of this was `npm install` versus `pulumi up`") from the timestamps
on the lines *inside* that test's block (the `command.go:46: **** Invoke ...`
lines). Those all get stamped with the moment the test's buffered verbose
output was flushed to the log — which `go test -v` does once, when the test
completes — not the moment each line actually happened. Diff two of them and
you get a near-zero, meaningless number, not a real sub-phase duration. If you
need that breakdown, you have to instrument the test itself (or capture the
`--event-log` JSON `pulumi up`/`destroy` already writes, which isn't uploaded
anywhere today).

This matters for one of #3992's stated goals: YAML programs have no
`package.json`/`requirements.txt`/`*.csproj`/`go.mod`, so a YAML test's
`pulumi up` is the first real command it runs. Every `ProgramTest`-based
language test, by contrast, does its own per-test dependency install before
that — confirmed directly from a job log, not inferred:

```
# TestAccLoadbalancer (nodejs, ProgramTest):
command.go:46: **** Invoke '.../yarn install' in '/tmp/.../loadbalanc-...'
command.go:46: **** Invoke '.../yarn link @pulumi/gcp' in '/tmp/.../loadbalanc-...'
command.go:46: **** Invoke '.../pulumi login ...'
...

# TestAccDatasourceYAML (go, YAML via providertest):
command.go:46: **** Invoke '.../pulumi login ...'
command.go:46: **** Invoke '.../pulumi up ...'
```

(python pays `pip install -r requirements.txt` + `pip install -e sdk/python/bin`
per test, in a fresh venv; dotnet pays `dotnet add package ... --no-restore`;
go-language programs pay `go mod edit -replace` + `go mod tidy`.) A rough,
honest proxy for the size of that tax: `TestAccMinimal`/`TestAccMinimalPy`
declare zero resources and still cost 38-130s / ~30s respectively — almost
entirely install-and-harness overhead, not provider work.

## Worked example: the #3992 CI-time finding

Running the full milestone list used for that investigation
(`4185`/`4213`/`4245`/`4250`/`4280`/`4292`/`4322`, each a merge timestamp from
`gh pr view <n> --json mergedAt`) against `ci` (and `main`, the push-triggered
workflow before the `ci.yml` consolidation that happened partway through)
shows:

- `sum_of_means` (aggregate compute): ~56.4m -> ~51.6-53.5m, a modest
  reduction — real, but the smaller of the two findings.
- `max_of_means` (critical path): ~17.1m -> ~20.6-22.9m, because every YAML
  replacement test lands in the one lane (`go`) that `examples_yaml_test.go`
  is tagged for, and that lane already had the heaviest tests
  (`TestRegression794`, `TestLabelsCombinationsGo`). The `nodejs` and `dotnet`
  lanes got dramatically faster; the bottleneck simply moved to `go` instead
  of shrinking.

In short: less redundant testing and lower aggregate cost, but — as of
#4322 — no improvement yet to the actual wall-clock time a PR or merge waits
on, because the saved work was concentrated onto the one lane that was
already slowest.
