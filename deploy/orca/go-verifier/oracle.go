package main

// The default profile proves only the final Go toolchain/test criterion.
// For behavioral criteria the operator supplies a reviewed replacement at
// image build time. Never load a checker from the candidate checkout.
func (h Harness) oracle(scratch string) []Outcome { return nil }
