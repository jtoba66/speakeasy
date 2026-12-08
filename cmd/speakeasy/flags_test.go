package main

import (
	"reflect"
	"testing"
)

func TestFlagHelpers(t *testing.T) {
	args := []string{"-pool", "gno.land/r/x/vaulttok", "-amount=10", "-gas", "0.5", "-to", "g1x", "-max-fee", "5000"}
	if splitFlag(args, "gas") != "0.5" || splitFlag(args, "amount") != "10" || splitFlag(args, "gas-vault") != "" {
		t.Fatal("splitFlag")
	}
	got := setFlag(setFlag(dropFlag(dropFlag(args, "gas"), "max-fee"), "pool", "gno.land/r/speakeasy/vault"), "amount", "0.5")
	want := []string{"-to", "g1x", "-pool", "gno.land/r/speakeasy/vault", "-amount", "0.5"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
