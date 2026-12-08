// PKGPATH: gno.land/r/test
package test

import "gno.land/r/speakeasy/vault"

// The realm page of a fresh vault: no fee, no provider, the default keys
// and status lines.
func main() {
	println(vault.Render(""))
}

// Output:
// # Speakeasy vault
//
// Private payments in GNOT: deposit any amount, pay a speakeasy1 address with sender, recipient and amount hidden, and withdraw to any address.
//
// | | |
// |---|---|
// | Notes in tree | 0 |
// | Awaiting insertion | 0 |
// | Transactions | 0 |
// | Held for notes | 0 GNOT |
// | Current root | `2c324b764b7279a48b62c4b5c269c0b417b41373d745df3146177cada964c943` |
//
// ## This deployment
//
// - **No owner.** No admin, pause, upgrade or withdrawal key. Funds leave only with a valid zero knowledge proof.
// - **Protocol fee:** none.
// - **Association-set provider:** none.
// - **Proving keys:** from a multi-party setup ceremony held on 2026-12-02 with 3 contributors, each on their own device, built on the Perpetual Powers of Tau phase 1 and sealed with drand quicknet round 34484578. The keys are sound if any one contributor discarded their secret, and anyone can check the published transcript. This was a testnet ceremony; mainnet will get a new one.
// - **Status:** A prototype, not audited at the time of deployment. Not for real funds.
// - **Privacy limits:** deposits are public. Timing, unusual amounts and a small number of users can link a deposit to a withdrawal. Nodes and relayers see IP addresses; use Tor to hide yours.
