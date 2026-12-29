# bookkeeper

Find stale branches and repositories on a git forge, send notices through
[Apprise](https://github.com/caronc/apprise-api), and then delete branches or
archive or delete repositories.

**Status:** early development. The binary only prints its version; nothing
reads or changes a forge yet. See the [spec](docs/spec.md) for the intended
behaviour and the [plan](docs/plan.md) for the milestones.

## Development

```sh
nix develop
go build ./...
go test -race ./...
golangci-lint run
govulncheck ./...
yamllint .github
```

## Image

```sh
docker build -t bookkeeper .
docker run --rm bookkeeper
```

## License

[AGPL-3.0](LICENSE)
