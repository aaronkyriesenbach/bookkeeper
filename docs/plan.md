# bookkeeper v1 implementation plan

Implements [spec.md](spec.md). Where they disagree, the spec wins.

## Decisions taken in review

| Gap | Decision | Proved by |
| --- | --- | --- |
| Blocked items kept counting down | Only eligible items have a countdown | S1 |
| "Merged" could lose work | The merge must reach the default branch | P3 |
| Notices promised actions that did not exist yet | Unbuilt actions behave as `notify` | S9 |
| Overdue backlog after downtime or dry run | Quoted times expire | S4, S5 |
| Weak repository activity | Includes every branch head; reads fail closed | P2, S6 |
| Partial or truncated delivery | One destination, only `200`, split digests | N1-N3 |
| Late notice, then quick action | A late floor notice moves the action back | S3, S4 |
| Cap broke quoted times | Oldest first, announced as queued | S8 |
| Errors had no destination | Log, digest, exit code | R3 |
| Audit trail was only in pod logs | Actions table, written before acting | R4 |
| Ruleset protection | Checked alongside classic protection | P4 |
| Undefined config behaviour | Defaults, validation, globs and merging defined | C1-C3 |

## Tooling

| Need | Choice |
| --- | --- |
| Go | 1.26 |
| GitHub REST | `google/go-github/v94`, pinned. Its maintainer has said this may be the last release without sponsorship; it stays behind the forge interface |
| App authentication | `bradleyfalzon/ghinstallation/v2` |
| GraphQL (`updateRefs`) | One hand-written request over the same transport |
| SQLite | `modernc.org/sqlite`, pure Go, static binary |
| Cron | `robfig/cron/v3`, parser only |
| YAML | `goccy/go-yaml`, strict mode |
| Globs | `bmatcuk/doublestar/v4` |
| Logging | `log/slog`, JSON |
| Lint and checks | `golangci-lint`, `go test -race`, `govulncheck` |
| Dev environment | Nix flake providing Go and the tools above |
| Image | Multi-stage build, static binary, distroless, non-root, amd64 |
| CI and release | `aaronkyriesenbach/workflows`: `release-please` and `docker-build-push`, with a repo-local `checks` job |

## Layout

```text
cmd/bookkeeper/        flags, wiring, exit codes
internal/config/       load, validate, resolve rules per item
internal/forge/        forge-neutral types and interface
internal/forge/github/ auth, reads, mutations
internal/forge/fake/   in-memory forge for tests
internal/policy/       activity, staleness, eligibility (pure)
internal/schedule/     cron arithmetic, run time, next run (pure)
internal/countdown/    lifecycle state machine (pure)
internal/notify/       digest rendering, splitting, Apprise client
internal/store/        SQLite and migrations
internal/runner/       one pass
internal/server/       serve mode and health
```

## Interfaces

One `Forge` value serves one account.

```go
type Forge interface {
    Capabilities() Capabilities
    Repositories(ctx context.Context) ([]Repository, error)
    Inspect(ctx context.Context, repo Repository) (Snapshot, error)
    DeleteBranch(ctx context.Context, repo Repository, branch Branch) error
    ArchiveRepository(ctx context.Context, repo Repository) error
    DeleteRepository(ctx context.Context, repo Repository) error
}
```

- `Inspect` returns either a complete snapshot or an error. There are no partial snapshots, which is what enforces fail closed.
- `DeleteBranch` deletes only if the tip still equals `branch.Tip`.
- `ArchiveRepository` and `DeleteRepository` act only if the repository still matches `repo.Revision`, an opaque value `Inspect` reads before anything else. Otherwise they return `ErrRepositoryChanged`.
- Authorship, bot status, protection, pull requests and merge state arrive as neutral fields. No GitHub type leaves `forge/github`.

`policy` turns a snapshot and resolved settings into a verdict per item: ignored (with reason), ineligible (with reason), active, unstarted, or stale.

`countdown` is the core and has no I/O:

```go
func Plan(c State, current Terms, now time.Time, s *schedule.Schedule) (State, Step)
func Delivered(c State, step Step, now time.Time) State
func Held(c State, now time.Time, s *schedule.Schedule) (State, Step)
```

`Step` is one of nothing, send notice, announce queued, or act. Deliveries only advance on `Delivered`; the state `Plan` returns is always saved.

## State

| Table | Contents |
| --- | --- |
| `items` | repository ID, branch name, first seen |
| `countdowns` | item, action, `staleAfter`, `notices`, due time, expected run |
| `deliveries` | countdown, notice entry, delivered at |
| `actions` | item, action, commit SHA, started, finished, result, reported |
| `problems` | key, first seen, reported, cleared |
| `meta` | schedule in force |

Schema changes are numbered migrations applied at startup. A schema newer than the binary is a startup error.

## One pass

1. Load config, open state, take an exclusive lock.
2. If the schedule changed, move due times later to a scheduled run and queue the announcement.
3. For each account: authenticate and list repositories.
4. For each repository: inspect, judge, then plan each countdown. A failed inspect leaves its countdowns untouched.
5. Take due actions, oldest first and previously failed last, up to the cap. For each: inspect again, judge again, write the intent, act, write the result.
6. Build the digest from notices, completed actions, queued actions and new problems.
7. Send each message and record what was delivered.
8. Exit.

Drop state for an item only after a complete listing shows it is gone. On startup, resolve any action with an intent but no result by checking the forge. In a dry run, open state read-only if it exists and replace steps 5 and 7 with logging.

## Test scenarios

Written first, as table tests and multi-run simulations with a fake clock and fake forge.

| ID | Scenario and expected result |
| --- | --- |
| S1 | A stale branch has an open PR for a year, then the PR closes: full notice period starts |
| S2 | Six-hourly schedule, default notices: days 90, 113, 119, final, delete on day 120 |
| S3 | Floor notice fails once: retried, due time moves to a full floor later, never less warning than the floor. No action until it is delivered |
| S4 | With a schedule, two months without a successful evaluation (stopped runs, `dryRun`, failed listing, bad repository file): no action until floor notice and final are sent again |
| S5 | A missed run that does not delay the last entry, with runs no further apart than the floor: due time unchanged. A missed `final` run moves it one run. A missed due run on a weekly schedule expires it |
| S6 | PR lookup fails: no action, countdown kept |
| S7 | Daily, weekly and uneven schedules, and no schedule, run as declared: every action has at least floor warning and the countdown finishes |
| S8 | 200 items due with a cap of 20: oldest first, queued announced once, no due times move |
| S9 | A `notify` build is upgraded to `delete`: countdowns start fresh |
| S10 | Activity, ignoring, protecting, or changing `action`, `staleAfter` or `notices`: countdown discarded |
| S11 | `notices` of `[]`, `[30d]`, `[1d, final]`, `[final, 30d, 1d]`; `[final]` and duplicates rejected |
| S12 | Schedule changes to coarser or finer: due times only move later and are announced |
| S13 | A full cap of always-failing actions does not starve other items |
| P1 | Bot pushes and commits never count; unmatched authors count as human |
| P2 | Old repository with a recent human commit on a side branch is active |
| P3 | Squash-merged into default is merged; merged only into a feature branch is not |
| P4 | Ruleset or classic protection makes a branch ineligible |
| P5 | Tip moves between evaluation and deletion: not deleted |
| P6 | Fork and upstream repository files add up |
| C1 | Omitted `dryRun` is true; unknown keys fail startup |
| C2 | Rule precedence, `ignore` accumulation, multi-key matches |
| C3 | `release/*` does not match `release/a/b` |
| N1 | `204`, `404`, `424`, `500` and timeouts are not delivery |
| N2 | Long digest splits between items; one failed part leaves only its items undelivered |
| N3 | Nothing to report sends nothing |
| R1 | One account fails: the others run, exit `1` |
| R2 | Crash between acting and recording: resolved on the next run, not repeated |
| R3 | A persistent problem appears in one digest, not every digest |
| R4 | Every deleted branch SHA is in the state database |

## Milestones

Each milestone ends with a tagged release. Each work item is one reviewable PR.

### 0. Checks against real GitHub

Run before writing the adapter's delete and archive calls, because a "no" changes the design. Use a disposable repository on a personal account and on an organization.

| Check | If it fails |
| --- | --- |
| Activity API history depth | Rely on head commits and first seen; document the limit |
| Fork PRs against upstream visible | Treat forks with unreadable upstream as ineligible |
| `updateRefs` with `beforeOid` deletes a ref | Re-read the tip then delete; revise the safety rule first |
| Delete a user-owned repository | `delete` is organization-only; reject it at startup for users |
| Protection and rulesets visible without admin | Request the extra permission, or treat unknown as protected |
| Apprise response codes | Adjust the delivery rule |

Exit: each answer recorded in the spec.

### 1. Report only

App permissions: Metadata, Contents, Pull requests, Issues, all read.

1. Scaffold: module, flake, lint, CI, Dockerfile, release-please, licence, README.
2. `config`: schema, defaults, validation, rule resolution (C1-C3).
3. `policy`: activity and eligibility (P1-P4, P6), against `forge/fake`.
4. `forge/github`: authentication, installation matching, listing.
5. `forge/github`: `Inspect` with pagination, rate limits and retries.
6. `runner` and `cmd`: dry-run report listing each item's verdict and reason (R1).
7. Publish the image to ghcr.io on release.

Exit: a dry run over both real accounts completes; a person spot-checks every stale verdict; API calls per run fit the rate limit. If they do not, batch reads with GraphQL before milestone 2.

### 2. State and delivery

No new permissions. Every action behaves as `notify`.

1. `store`: schema, migrations, lock.
2. `schedule`: run time, rounding, next run.
3. `notify`: rendering, splitting, Apprise client (N1-N3).
4. `runner`: `notify` items, problems, exit codes, read-only dry run (R3).
5. `catalyst`, on the `platform` cluster: CronJob app, iSCSI PVC, app key set through Pulumi into OpenBao (`bookkeeper/github-app-private-key`) and read through an ExternalSecret, config, `appriseNotifiers`, image in `versions.ts`. Confirm a failed Job raises an alert.
6. Deploy with `dryRun: true`, review, then switch it off.

Exit: a week of scheduled runs with correct digests and no repeats.

### 3. Countdowns and branch deletion

Add Contents write.

1. `countdown`: the state machine (S2-S5, S7, S10, S11).
2. `runner`: countdowns, schedule changes, digest entries (S1, S6, S9, S12).
3. `forge/github`: `DeleteBranch` with compare-and-swap (P5).
4. `runner`: cap, queueing, recheck, audit, crash recovery (S8, S13, R2, R4).
5. End-to-end run on a disposable repository with `h` durations.
6. Deploy.

Exit: the end-to-end run deletes exactly the expected branches. Before the first real due date, a person reviews the queued list. Countdowns start at deploy, so this is at least 30 days later.

### 4. Repository actions and serve

Add Administration write.

1. `countdown` and `runner` for repository items.
2. `forge/github`: archive and delete.
3. `server`: `serve`, health endpoint, graceful shutdown, no overlapping runs.
4. End-to-end run on disposable repositories.
5. Deploy with `action: archive`; document `delete`, and that it never removes a non-public repository that has forks.

Exit: v1.0.0.

## Steps only a person takes

- Approve this plan and the spec revision.
- Create and install each GitHub App, and approve each permission increase.
- Supply each GitHub App private key to the infra repo's Pulumi secrets stack, which writes it to OpenBao (`bookkeeper/github-app-private-key`).
- Create the disposable test repositories, or authorise their creation.
- Turn `dryRun` off, and review queued actions before the first deletions and archives.

## Risks

| Risk | Handling |
| --- | --- |
| Data loss from a wrong verdict | Pure, scenario-tested core; fail closed; floor; cap; SHA audit |
| Rate limits on large accounts | Measure in milestone 1; batch with GraphQL |
| Lost state volume | Countdowns restart, which only delays |
| Lost state volume removes audit | SHAs are also in logs and digests |
| One broken Apprise service stalls everything | Exit `1` raises an alert; keep `tag` narrow |
| `go-github` goes unmaintained | Confined to `forge/github` |
