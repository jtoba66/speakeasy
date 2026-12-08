package pool

import "strconv"

// Protocol fee: a share of every withdrawal, paid to Treasury. Deposits and
// private transfers pay none. `speakeasy deploy -protocol-fee 0.75 -treasury
// g1…` rewrites the two lines below; the default deploys with no fee. The
// rate is fixed for the life of the deployment and can never exceed
// maxProtocolFeeBps (1%).

// ProtocolFeeBps is the fee in basis points (75 = 0.75%).
const ProtocolFeeBps int64 = 0

// Treasury receives the protocol fee.
const Treasury = ""

const maxProtocolFeeBps = 100

func init() {
	if ProtocolFeeBps < 0 || ProtocolFeeBps > maxProtocolFeeBps {
		panic("protocol fee must be between 0 and " + strconv.Itoa(maxProtocolFeeBps) + " basis points")
	}
	if ProtocolFeeBps > 0 && !address(Treasury).IsValid() {
		panic("a protocol fee needs a valid treasury address")
	}
}

// protocolFee is the fee on amount leaving the realm, rounded up so every
// exit pays at least 1 unit. Split so amount*bps cannot overflow for any
// amount below 2^62.
func protocolFee(amount int64) int64 {
	if ProtocolFeeBps == 0 || amount <= 0 {
		return 0
	}
	return amount/10000*ProtocolFeeBps + (amount%10000*ProtocolFeeBps+9999)/10000
}

// ProtocolFee returns the fee in basis points, for clients.
func ProtocolFee() int64 { return ProtocolFeeBps }

// TreasuryAddress returns where the protocol fee goes ("" when there is none).
func TreasuryAddress() string { return Treasury }
