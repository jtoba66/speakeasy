# Security policy

Speakeasy is a testnet prototype. Its realms hold testnet funds only, and
it has had internal reviews, not an outside audit. Its proving keys come
from a multi party ceremony on testnet ([docs/ceremony.md](docs/ceremony.md)).

Proofs are checked on the BN254 curve. On December 6, 2026 the Ethereum
Foundation advised treating BN254 as insecure; no break has been shown. A mainnet vault waits for a stronger curve; see the README's
"BN254 and the post-quantum path" and `docs/decisions.md` §13.

## Reporting a vulnerability

Please do not open a public issue. Report it privately through GitHub:
**Security**, then **Report a vulnerability**, on this repository
(https://github.com/speakeasy-gno/speakeasy/security/advisories/new).

Include what an attacker can do, the steps or a proof of concept, and the
realm path or commit you tested. One report per issue. We answer within
3 business days.

Deployed realms cannot be changed. A fix ships as a new realm at a new
path, and the app and relayers move to it. Funds in the old realm stay
withdrawable with a proof.

## Scope

- The realms in `realm/r/speakeasy`
- The circuits, prover and verifier in `internal/`
- The relayer, the CLI and the web app
- The trusted setup ceremony tools

Known issues and accepted risks are listed in
[docs/audit.md](docs/audit.md), which is also the brief for auditors, and
the threat model is in [docs/design.md](docs/design.md#threat-model-and-known-limits).
