# Contributing

Thanks for helping. Speakeasy holds other people's funds, so changes to
the realms, circuits and prover get the most scrutiny.

## Before you open a pull request

1. Build and test with the versions in the [README](README.md#run-it-locally).
2. Run the checks CI runs:
   ```sh
   gofmt -l .                       # prints nothing
   go vet ./...
   go test ./...
   make test-realm GNOROOT=~/src/gno
   ```
3. If you changed a realm or a circuit, regenerate the test vectors
   (`make vectors`) and commit them with the change. Files that start with
   `Code generated` are written by `speakeasy testvectors`: change the
   generator, not the file.
4. If you changed a flow a user sees, run `make e2e` and `make e2e-web`.

## Realms

Realm code follows gno's [security guide](https://github.com/gnolang/gno/blob/master/docs/resources/gno-security-guide.md)
and its [review checklist](https://github.com/gnolang/gno/blob/master/docs/resources/gno-ai-contract-review.md).
In short: every public function that takes `cur realm` checks
`cur.IsCurrent()`, no function returns a pointer to realm state, and
`Render` writes nothing a caller controls without escaping it.

Deployed realms cannot be changed. A change to a deployed realm is a new
realm at a new path.

## Commits and pull requests

Commit messages and pull request titles use
[Conventional Commits](https://www.conventionalcommits.org/), with the
area as the scope:

```
feat(vault): accept proofs against the previous association root
fix(relayer): retry an insert after a stale root
docs(ceremony): explain the beacon round
```

Types: `feat`, `fix`, `perf`, `refactor`, `test`, `docs`, `chore`, `ci`.
Scopes: `vault`, `pool`, `circuits`, `prover`, `relayer`, `cli`, `web`,
`ceremony`, `ci`, `docs`. Mark a change that breaks a saved note, a key
file or an API with `!`, as in `feat(prover)!:`.

## Security issues

Do not open an issue for a vulnerability. See [SECURITY.md](SECURITY.md).
