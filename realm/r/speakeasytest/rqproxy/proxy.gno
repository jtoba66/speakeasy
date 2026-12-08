// Package rqproxy forwards a Ragequit to the provider test vault from its
// own address, so a filetest can show the vault refusing a ragequit from
// anyone but the original depositor.
package rqproxy

import vault "gno.land/r/speakeasytest/vaultasp"

// Ragequit calls the vault's Ragequit as this realm.
func Ragequit(cur realm, label, labelRoot, labelProof, proof, proofRoot, nullifier0, nullifier1, output0, output1 []byte,
	extAmount int64, enc0, enc1 []byte) {
	vault.Ragequit(cross(cur), label, labelRoot, labelProof, proof, proofRoot, nullifier0, nullifier1, output0, output1, extAmount, enc0, enc1)
}
