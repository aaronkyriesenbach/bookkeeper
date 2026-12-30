# bookkeeper

Find stale branches and repositories on GitHub and send notices through
[Apprise](https://github.com/caronc/apprise-api).

**Status:** early development. bookkeeper can delete branches and archive or
delete repositories when its GitHub App is allowed to. These actions destroy
data, so keep `dryRun: true` until you have checked what it reports. See the
[spec](docs/spec.md) for the behaviour and the [plan](docs/plan.md) for the
milestones.

## Usage

```text
bookkeeper run --config FILE
bookkeeper serve --config FILE [--listen ADDRESS]
bookkeeper version
```

- `run` makes one pass and exits.
- `serve` makes a pass at each `schedule` time (`schedule` is required) and
  answers `GET /healthz` on `--listen` (default `:8080`). It does not make a
  pass at startup.

Logs are JSON on stdout. Configuration and usage errors go to stderr.

| Exit code | Meaning |
| --- | --- |
| `0` | `run` succeeded, or `serve` shut down cleanly |
| `1` | `run` hit a failure or a problem other than an invalid repository file, or `serve` failed |
| `2` | invalid usage or configuration |

## Configuration

Start from [config.example.yaml](config.example.yaml). With `dryRun: true` (the
default) bookkeeper only logs what it would do: it sends nothing and writes no
state. With `dryRun: false`, `apprise` is required.

A repository can be skipped with the `bookkeeper-ignore` topic, or with a
`bookkeeper.yaml` (or `.bookkeeper.yaml`) on its default branch; see the
[spec](docs/spec.md#per-repository).

## GitHub App

Each entry in `forge.accounts` needs its own private GitHub App, installed on
that personal account or organization, with these repository permissions:

| Permission | To report | To act |
| --- | --- | --- |
| Metadata | Read | Read |
| Contents | Read | Write, to delete branches |
| Pull requests | Read | Read |
| Issues | Read | Read |
| Administration | none | Write, to archive or delete repositories |

An action the app has not been granted behaves as `notify` (one notice when an
item becomes stale). Every action also needs read access to Contents, Pull
requests and Issues, so that no activity is hidden from it. Permissions are read
when a run starts. Once an action becomes possible, its items start a new
countdown.

Deleting a private or internal repository also deletes its private forks. With
repository action `delete`, bookkeeper therefore never deletes a repository that
is not public and has forks, or whose fork count is unknown. Archiving and
`notify` are not affected.

Set `appId` to the app's ID and `privateKeyFile` to a private key generated for
it.

## Container

State lives in `/data` (`stateFile` defaults to `/data/bookkeeper.db`). The image
runs as UID 65532, which must be able to read the config and key files and write
to `/data`. A new named volume gets the right ownership from the image; for a
bind mount or other volume, set it yourself (in Kubernetes, `fsGroup: 65532`).
Run only one instance against a state file.

```sh
docker build -t bookkeeper .
docker run --rm \
  -v "$PWD/config.yaml:/config.yaml:ro" \
  -v "$PWD/secrets:/secrets:ro" \
  -v bookkeeper-data:/data \
  bookkeeper run --config /config.yaml
```

To serve instead, add `-p 8080:8080` and replace `run` with `serve`.

## Development

```sh
nix develop
lefthook install  # once per clone: lint on every commit
go build ./...
go test -race ./...
golangci-lint run
govulncheck ./...
yamllint .github
```

## License

[AGPL-3.0](LICENSE)
