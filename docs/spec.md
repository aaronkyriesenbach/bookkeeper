# bookkeeper v1 spec

Status: revised after pre-implementation review, pending approval. Implementation not started.

## Purpose

Find stale branches and repositories on a git forge, send notices through Apprise, and then delete branches or archive/delete repositories.

- Written in Go, shipped as a container, published to ghcr.io.
- Public repository `aaronkyriesenbach/bookkeeper`, AGPL-3.0.
- GitHub is the only forge in v1, authenticated with one private GitHub App per account. Personal accounts and organizations are both supported.
- Core logic and all configuration are forge-neutral. Forge specifics stay behind one interface.

## Terminology

| Term | Meaning |
| --- | --- |
| Activity | Something a human did. Bots never count. |
| Stale | No activity for `staleAfter`. |
| Eligible | In scope, and nothing blocks the action. |
| Action | What happens to a stale item: delete a branch, archive or delete a repository, or nothing (`notify`). |
| Notice | A message saying an item is stale and, if there is an action, when it will happen. |
| Countdown | The stored progress of one eligible stale item towards its action. |
| Notice period | The longest duration in `notices`. |
| Floor | The shortest duration in `notices`. The least warning any action gets. |
| Due time | The earliest time the action can happen. |
| Final notice | The notice sent on the last run before the action. |
| Run time | The scheduled time of a run if it started within 10 minutes after or 1 minute before one, otherwise its start time. |

## Activity

- Branch: the newest of a human push, a human-authored head commit, or branch creation by a human.
- Repository: the newest of the activity of any of its branches, a human push to or deletion of a branch that no longer exists, a human issue or pull request timeline event (including a fork's pull requests against its upstream), or repository creation by a human. A creator the forge does not name counts as human.
- A head commit counts from its author date. A commit whose author matches no account counts as human. Dates in the future count as now.
- If no human activity can be established, the clock starts when bookkeeper first sees the item.
- Bots are accounts the forge marks as bots, plus `ignoredActors` (logins, case-insensitive).

## Eligibility

An item is eligible when all of these hold.

| | Branch | Repository |
| --- | --- | --- |
| Not ignored | yes | yes |
| Archived | The repository must not be archived | Only with `includeArchived`, and never to archive it again |
| Open pull requests | Not the head or base of one | None, when `blockOnOpenPRs` |
| Other | Not default, not protected, and merged unless `includeUnmerged` | With action `delete`: public, or reported to have no forks |

Deleting a private or internal repository also deletes its private forks. With action `delete`, a repository that is not public is therefore ineligible if it has forks or its fork count is unknown. Archiving and `notify` are not affected.

Only eligible, stale items have a countdown.

- Activity, or losing eligibility, discards the countdown. The item later gets a full notice period.
- A failed or incomplete read is neither. The item is skipped for that run and its countdown is kept.

## Lifecycle

```text
active -> stale -> notices -> final notice -> acted
  ^__ activity or lost eligibility resets ___|
```

1. When an eligible item is stale, bookkeeper sends the first notice. The countdown starts when that notice is delivered, with a due time of `run time + notice period`. A notice counts as delivered at the run time of the run that sent it.
2. Each `notices` entry is sent once. If several are due in one run, only the most urgent is sent.
3. The action runs at or after the due time, and only if the last entry was delivered in an earlier run. The last entry is `final` if configured, otherwise the shortest duration, whatever the list order. With `schedule` set, if `final` goes out at or after the due time and rule 4 does not apply, the due time moves to the next run.
4. The **floor notice** is the shortest duration entry, or a `final` sent in its place. It must be delivered at least the floor before the due time. If it would arrive later than that, the due time moves to `run time + floor` and the floor notice is sent. The new due time counts only once that notice is delivered.
5. A quoted time **expires**. With `schedule` set, if the action has not happened within the floor after the run it was expected on, the floor and final notices are owed again, so rule 4 applies. The expected run is the due time, or the next run after one that held the item back under `maxActionsPerRun`. This covers outages, failed reads, failing actions and dry runs.
6. A failed delivery is retried. A due time that moves is announced.
7. Old items found on the first run get the full notice period.
8. A countdown records its action, `staleAfter` and `notices`. Changing any of them restarts it. Changing `schedule` only moves the due time later, to a scheduled run, and announces it.
9. `notices: []` acts as soon as the item is eligible and stale. This is the only way to act without notice.
10. A `notify` action sends one notice when the item becomes stale.

A non-empty `notices` list needs at least one duration and has no duplicates. `final` is optional.

### Due times and the schedule

bookkeeper quotes an exact action time only when it knows the schedule.

| | `schedule` set | `schedule` not set |
| --- | --- | --- |
| Due time | Rounded up to a scheduled run | As computed |
| Notices say | The exact date and time of the action | The action happens on or after a date |
| Duration notice `d` is sent | On the last scheduled run at or before `due - d` | On the first run at or after `due - d` |
| `final` is sent | On the last scheduled run before the due time | On the first run at or after the due time, saying the action happens on the next run |
| Action happens | At the due time | On the run after `final` |
| Quoted times expire | Yes | No, as no exact time was quoted |

An action held back by `maxActionsPerRun` happens later than the quoted time.

## Scope of each action

### Branches

- Default action: `delete`. Only merged branches are included.
- Merged means one of:
  - contained in the repository's default branch;
  - the tip is still the head of a pull request merged into the repository's default branch;
  - for a fork, the tip is still the head of a pull request merged into the upstream's default branch.
- `includeUnmerged: true` also includes unmerged branches. v1 keeps no backup of them.

### Repositories

- Default action: `archive`. `delete` is opt-in.
- The action is a global setting. Rules and repository config cannot change it.
- Open pull requests block the action, including ones from a fork to its upstream (`blockOnOpenPRs: true`).
- Archived repositories are skipped (`includeArchived: false`).
- Forks are treated like any other repository.

## Safety rules

These are not configurable.

- Never delete a default or protected branch. Protected covers classic branch protection and any active ruleset that blocks deletion. GitHub does not enforce rulesets on private repositories of free plans, and says so; only classic protection counts there.
- A branch that shares no history with the default branch is not contained in it.
- Never delete a branch that is the head or base of an open pull request, including an upstream one.
- Never delete a private or internal repository that has forks, or whose fork count is unknown.
- Fail closed: if any read needed to judge an item fails or is incomplete, take no action on it. A failed lookup never means "none".
- Re-check activity and eligibility immediately before acting.
- Delete a branch only if its tip is still the commit that was evaluated at the start of the run. A branch whose tip has moved since is not deleted in that run, even if it is still stale. It keeps its countdown unless the re-check finds activity or lost eligibility.
- Archive or delete a repository only if it still matches what the re-check read when it began: last push, open issue and pull request count, topics, archived state, visibility and fork count. These are compared once more just before acting. A changed repository is left alone, is not a problem, and keeps its countdown for a later run to judge. A change that alters none of these, such as a new comment, is not detected at this step.
- Attempt no more than `maxActionsPerRun` actions in one run, oldest due time first, with previously failed actions last. The rest keep their countdowns and are announced once as queued.
- Record every action, with the commit SHA for branches, in the log and in the state database. The record is written before the action is attempted.

## Notifications

- Apprise API only, using either a saved configuration (`key`, `tag`) or `urls`. `tag` is optional unless the server locks its configuration, which rejects a notification without one.
- There is one destination. Each run sends it one digest, grouped by repository, or nothing if there is nothing to say.
- A digest longer than `maxBodyLength` is split between items. An item counts as delivered only when the message holding it was delivered.
- Only HTTP `200` counts as delivered. Apprise returns `424` if any service fails or no tag matches, so point `tag` only at services that must all succeed.
- The digest also lists actions completed (with branch SHAs), queued actions, and new problems. Completed actions and problems are repeated until delivered.
- Times are shown in `timezone`.

## Problems

A problem is an account that fails to authenticate or has no installation, an incomplete read, a failed delivery, a failed action, an expired countdown, or an invalid repository file.

- Every problem is logged. It appears in one digest until it clears and recurs.
- `bookkeeper run` exits `0` on success, `1` if any problem other than an invalid repository file occurred, and `2` for invalid central config.
- One failing account or repository does not stop the others.

## Configuration

### Central

```yaml
dryRun: true
schedule: "0 */6 * * *"
timezone: UTC
maxActionsPerRun: 20
stateFile: /data/bookkeeper.db

forge:
  type: github
  accounts:
    - name: aaronkyriesenbach
      appId: 123456
      privateKeyFile: /secrets/aaronkyriesenbach.pem
    - name: example-org
      appId: 234567
      privateKeyFile: /secrets/example-org.pem

apprise:
  url: http://apprise.apprise.svc:8000
  key: bookkeeper
  tag: info
  maxBodyLength: 8000

ignoredActors: []

branches:
  staleAfter: 90d
  notices: [30d, 7d, 1d, final]
  action: delete
  includeUnmerged: false
  ignore:
    - "release/*"

repositories:
  staleAfter: 365d
  notices: [30d, 7d, 1d, final]
  action: archive
  blockOnOpenPRs: true
  includeArchived: false

rules:
  - match:
      fork: true
    branches:
      staleAfter: 180d
```

With these branch defaults and a known schedule, notices go out on days 90, 113 and 119, the final notice on the last run before day 120, and deletion on day 120. The `rules` entry and the `ignore` pattern are examples, not defaults.

- Defaults are the values shown above for `dryRun`, `timezone`, `maxActionsPerRun`, `stateFile`, `maxBodyLength` and the `branches` and `repositories` settings. `ignore`, `ignoredActors` and `rules` default to empty.
- Unknown keys are a startup error.
- Durations are a whole number followed by `h`, `d` or `w`. A day is 24 hours.
- `schedule` is a five-field cron expression, read in `timezone`.
- `apprise` is required unless `dryRun` is true.

Each `accounts` entry is a personal account or organization with its own private app, registered under and installed on that account. bookkeeper only acts on the installation that matches `name`. An empty list or a repeated `name` is a startup error.

`dryRun: true` logs what would happen, including items whose clock has not started because no activity was found. It sends nothing, changes nothing and writes no state.

### Rules

- `rules` match on `fork`, `visibility` (`public`, `private`, `internal`) or `branch` (glob), never on repository names. All keys in one `match` must match.
- Later matches override earlier ones field by field. `ignore` is the exception: patterns from all sources add up.
- Rules may set `staleAfter` and `notices`, plus `action`, `includeUnmerged` and `ignore` for branches. A rule matching on `branch` may only set `branches`.
- In globs, `*` does not cross `/` and `**` does.

### Per repository

`bookkeeper.yaml` or `.bookkeeper.yaml` at the root of the default branch. It can only ignore things.

```yaml
ignore: false
branches:
  ignore:
    - "experiment/*"
```

- `ignore: true` ignores the whole repository.
- A `bookkeeper-ignore` topic does the same without a commit.
- An invalid file, an unknown key, or both filenames present means the repository is skipped and reported.
- A fork also applies its upstream's file. The two add up: either can ignore.
- Reports list every ignored repository and why.

## Runtime

- `bookkeeper run`: one pass, then exit.
- `bookkeeper serve`: runs on `schedule`, with a health endpoint.
- Both take `--config`.
- `schedule` is required for `serve` and optional for `run`. If set for a scheduled job, it should match the job's own schedule. A mismatch can make quoted times wrong, or stop actions by expiring them if runs are much rarer than declared, but never removes the floor or the final notice.
- Running less often than daily collapses the closer notices.
- Without `schedule`, the run after `final` may be only moments later, for example a manual second run.
- State is SQLite on a persistent volume. Losing it restarts all countdowns.
- State identifies items by the forge's repository ID and the branch name, so renaming or transferring a repository keeps its countdowns.
- Single instance only.

## Deployment

A CronJob on the `platform` cluster through `catalyst`: state on an iSCSI volume (the image runs as UID 65532, so set `fsGroup: 65532`), the GitHub App private key set through Pulumi into OpenBao (`bookkeeper/github-app-private-key`) and delivered by External Secrets, `bookkeeper` added to `appriseNotifiers`, `concurrencyPolicy: Forbid`, and `schedule` and `timezone` set to match the CronJob.

## Milestones

1. Report only: app authentication, scan, evaluation, dry-run output, Dockerfile, CI with release-please.
2. State and delivery, plus the `catalyst` deployment.
3. Countdowns and branch deletion.
4. Repository archive and delete, and `serve` mode.

An action that the running version cannot perform, or that the app has not been granted permission for, behaves as `notify`, so bookkeeper never promises an action it cannot take. Deleting branches needs Contents write; archiving and deleting repositories need Administration write. Every action also needs read access to Contents, Pull requests and Issues, because without it activity could be hidden. When the action becomes possible, rule 8 starts a fresh countdown.

## To verify in milestone 1

- Whether an app installed on a user account can delete that user's repositories.

Answered:

- A read-only installation sees classic protection and, on public repositories, rulesets.
- It sees a fork's open, closed and merged pull requests against upstream.
- An installation with Contents write deletes branches with `updateRefs` and `beforeOid`, including ones containing workflow files. A moved or missing ref fails with a generic error. GitHub refuses protected and default branches.

- The repository activity API returns nothing older than about early 2023, so head commits and first seen cover older history.
- Apprise 2.0.2 returns `200` on success, `424` when any service fails or no tag matches, `404` for an unknown key and `400` for a missing tag on a locked server.

## Not in v1

Branch backups, other forges, per-repository behaviour overrides, multiple notification destinations, a web UI, snoozing, repeat reminders, and high availability.
