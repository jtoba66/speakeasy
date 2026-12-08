package pool

import (
	"chain/runtime"
	"encoding/hex"
)

// ASP is the association-set provider (Privacy Pools), set at deploy time.
// Empty means none: withdrawals prove membership in the pool tree itself
// and nothing changes for users. With a provider, every withdrawal must
// also prove its deposit is in a set the provider published, so users can
// show their funds are not from deposits the provider excludes, without
// revealing which deposit is theirs. The provider can never move funds.
//
// Liveness: deposits open only after the provider's first publish, and if
// it then stays silent for aspTimeout blocks, the pool falls back to no
// provider (withdrawals prove against the pool tree), so a lost or
// abandoned provider key can never lock funds in. A deposit the provider
// keeps excluding while it stays active waits; that is the point of the
// option, and it is chosen at deploy time.
const ASP = ""

const (
	// Only the latest root and the one before are accepted, so a deposit
	// the provider drops stops working after its next publish.
	assocHistory = 2
	aspTimeout   = 120_960 // blocks, about a week at 5 s
)

var (
	assocRoots  [assocHistory]string
	assocHead   int
	assocURI    string
	lastPublish int64 // block height of the latest publish
)

// PublishAssociation records a new association-set root (a Poseidon2 tree
// of approved commitments, same shape as the pool tree) and where clients
// can download its leaves. Only the provider may call it.
func PublishAssociation(cur realm, root []byte, uri string) {
	if !cur.IsCurrent() {
		panic("spoofed realm")
	}
	if ASP == "" {
		panic("this pool has no association-set provider")
	}
	if cur.Previous().Address() != address(ASP) {
		panic("only the association-set provider can publish")
	}
	if !isFieldElement(root) || isZero(root) {
		panic("root must be a non-zero canonical 32-byte field element")
	}
	if len(uri) > 256 {
		panic("uri too long")
	}
	assocRoots[assocHead] = string(root)
	assocHead = (assocHead + 1) % assocHistory
	assocURI = uri
	lastPublish = runtime.ChainHeight()
}

// aspActive reports whether withdrawals must use the provider's sets:
// a provider exists and has published within aspTimeout blocks.
func aspActive() bool {
	return ASP != "" && lastPublish > 0 && runtime.ChainHeight()-lastPublish <= aspTimeout
}

// checkDepositOpen refuses deposits before the provider's first set, so no
// deposit can predate the provider's attention.
func checkDepositOpen() {
	if ASP != "" && lastPublish == 0 {
		panic("deposits open after the association-set provider publishes its first set")
	}
}

// checkAssoc enforces the association root a withdrawal proved against.
func checkAssoc(assocRoot, proofRoot []byte) {
	if !aspActive() {
		if string(assocRoot) != string(proofRoot) {
			panic("no association-set provider: the association root must equal the root")
		}
		return
	}
	for _, r := range assocRoots {
		if r != "" && r == string(assocRoot) {
			return
		}
	}
	panic("unknown association root")
}

// AssociationProvider returns the provider's address ("" when none).
func AssociationProvider() string { return ASP }

// AssociationActive reports whether withdrawals currently need a provider
// set (false with no provider, or after it went silent for aspTimeout).
func AssociationActive() bool { return aspActive() }

// AssociationRoot returns the latest published root as hex ("" when none).
func AssociationRoot() string {
	return hex.EncodeToString([]byte(assocRoots[(assocHead+assocHistory-1)%assocHistory]))
}

// AssociationURI returns where the latest set's leaves are published.
func AssociationURI() string { return assocURI }
