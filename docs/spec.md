# bookkeeper v1 spec

Status: approved. Implementation not started.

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
| Action | What happens to a stale item: delete a branch, archive or delete a repository, or nothing (`notify`). |
| Notice | A message saying an item is stale and, if there is an action, exactly when it will happen. |
| Notice period | Time from the first delivered notice to the action. Equals the longest entry in `notices`. |
| Due time | The earliest time the action can happen. |
| Final notice | The notice sent on the last run before the action. |

## Activity

- Branch: the newest of a human push, a human-authored head commit, or branch creation by a human.
- Repository: the newest of a human push to any branch, human issue or pull request activity, or repository creation.
- If no human activity can be established, the clock starts when bookkeeper first sees the item.
- Bots are accounts the forge marks as bots, plus `ignoredActors`.

## Lifecycle

```text
active -> stale -> notices -> final notice -> acted
  ^______ any human activity resets ______|
```

1. When an item is stale, bookkeeper sends the first notice. The due time is `now + notice period`.
2. Each `notices` entry is sent once. If several are overdue in one run, only the most urgent is sent.
3. The action runs at or after the due time, and only after the last configured notice was delivered in an earlier run.
4. When `final` is sent, and what notices say, depends on whether the schedule is known (see below).
5. A failed delivery is retried. If it delays the action, the new due time is announced.
6. Old items found on the first run get the full notice period.
7. Changing an item's action restarts its countdown.
8. `notices: []` acts as soon as the item is stale. This is the only way to act without notice.
9. A `notify` action sends one notice when the item becomes stale.

### Due times and the schedule

bookkeeper quotes an exact action time only when it knows the schedule.

| | `schedule` set | `schedule` not set |
| --- | --- | --- |
| Due time | Moved to the first later scheduled run at or after `now + notice period` | `now + notice period` |
| Notices say | The exact date and time of the action | The action happens on or after a date |
| `final` is sent | On the last scheduled run before the due time | On the first run at or after the due time, saying the action happens on the next run |
| Action happens | At the due time | On the run after `final` |

## Scope of each action

### Branches

- Default action: `delete`. Only merged branches are included.
- Merged means contained in the default branch, or the head of a merged pull request still equals the branch tip.
- `includeUnmerged: true` also includes unmerged branches. v1 keeps no backup of them.

### Repositories

- Default action: `archive`. `delete` is opt-in.
- The action is a global setting. Rules and repository config cannot change it.
- Open pull requests block the action, including ones from a fork to its upstream (`blockOnOpenPRs: true`).
- Archived repositories are skipped (`includeArchived: false`).
- Forks are treated like any other repository.

## Safety rules

These are not configurable.

- Never delete a default or protected branch.
- Never delete a branch that is the head or base of an open pull request, including an upstream one.
- Re-check eligibility immediately before acting.
- Delete a branch only if its tip is still the commit that was evaluated.
- Take no more than `maxActionsPerRun` actions in one run.
- Log every action, with the commit SHA for branches.

## Notifications

- Apprise API only, using either a saved configuration (`key`, `tag`) or `urls`.
- One digest per run per destination, grouped by repository.
- The digest also lists actions completed in that run, with branch SHAs.
- Any response other than success, including `424`, counts as not delivered.

## Configuration

### Central

```yaml
dryRun: true
schedule: "0 */6 * * *"
timezone: UTC
maxActionsPerRun: 20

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

With these branch defaults and a known schedule, notices go out on days 90, 113 and 119, the final notice on the last run before day 120, and deletion on day 120. The `rules` entry is an example, not a default.

Each `accounts` entry is a personal account or organization with its own private app, registered under and installed on that account. bookkeeper only acts on the installation that matches `name`. An empty list or a repeated `name` is a startup error. If an account fails to authenticate or has no installation, it is reported and the other accounts still run.

`dryRun: true` logs what would happen. It sends nothing, changes nothing and stores no state.

`rules` match on `fork`, `visibility` or `branch` (glob), never on repository names. Later matches override earlier ones field by field. Rules may set `staleAfter` and `notices`, plus `action`, `includeUnmerged` and `ignore` for branches.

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
- A fork inherits this file from its upstream. Reports list every ignored repository and why.

## Runtime

- `bookkeeper run`: one pass, then exit.
- `bookkeeper serve`: runs on `schedule`, with a health endpoint.
- `schedule` is required for `serve` and optional for `run`. If set for a scheduled job, it should match the job's own schedule. A mismatch can make quoted times wrong, but never removes the final notice.
- Running less often than daily collapses the closer notices.
- State is SQLite on a persistent volume. Losing it restarts all countdowns.
- Single instance only.

## Deployment

A CronJob on cluster0 through `catalyst`: state on an iSCSI volume, secrets through External Secrets, `bookkeeper` added to `appriseNotifiers`, and `schedule` set to match the CronJob.

## Milestones

1. Report only: app authentication, scan, evaluation, dry-run output, Dockerfile, CI with release-please.
2. State and notices, plus the `catalyst` deployment.
3. Branch deletion.
4. Repository archive and delete, and `serve` mode.

## To verify in milestone 1

- How far back the repository activity API goes.
- Whether the app can see a fork's open pull requests against upstream.
- Whether an app installation can delete branches with a compare-and-swap (`updateRefs` with `beforeOid`).
- Whether an app installed on a user account can delete that user's repositories.

## Not in v1

Branch backups, other forges, per-repository behaviour overrides, a web UI, snoozing, repeat reminders, and high availability.
