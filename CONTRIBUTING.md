# Contributing

Thanks for helping. Open an issue first for anything larger than a small fix,
so the direction is agreed before the work is done.

## Set up

You need Go (the version in `scaffold/go.mod`), [lefthook](https://lefthook.dev)
and the golangci-lint version in `archtest/golangci/VERSION` (`make lint`
says how to install it). Docker is needed for the scaffold's tests: they
start PostgreSQL and an S3-compatible store.

```sh
lefthook install   # once: format, tidy and lint before each commit, every test before each push
make lint          # both modules, with the shared lint configuration
make test          # both modules; needs Docker
make check         # format, tidy, lint and tests: everything
```

CI runs the format, tidy and lint checks and the archtest tests; the
scaffold's full suite runs on your machine (the pre-push hook), so run
`make check` before you open a pull request.

## Changing an archtest rule

Read [Changing a rule](archtest/rules.md#changing-a-rule) first. In short:
a change to what a check reports, in either direction, a new linter version
or a change to the shared lint configuration is a **new major version** with
a new import path; only fixes and additions that cannot turn a passing
project red are minor or patch releases.

## Versions and the changelog

Both modules follow [semantic versioning](README.md#versioning). A change
users can see gets an entry in [`CHANGELOG.md`](CHANGELOG.md) under its
release, and every breaking change gets a **Migrate by hand** entry. The
maintainer cuts releases ([Releasing](README.md#releasing)); you don't need
to tag or bump versions.

## License

By contributing you agree that your contribution is licensed under the
[Apache License 2.0](LICENSE).
