// Copyright (c) the go-avkit authors.
// SPDX-License-Identifier: BSD-3-Clause

package vp8enc

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// goldenWebM is the SHA-256 of the file encodeSeq writes for testOptions. It is
// one constant for every lane of CI: the scalar lanes and the lanes built with
// GOEXPERIMENT=simd (govpx compiles its AVX2 and arm64 kernels only under it)
// must write the same bytes, and a lane whose output differs fails here. Measured
// at 720p as well, the two builds write identical files (go-avkit/avkit#134).
// Change it only with a change of the encoder: a new govpx whose bitstream moved
// updates it in the same commit as the bump.
const goldenWebM = "28e26f9bdc5e241eb2503e2f542982ffc68ad9e2102d6522904ab674eeb805e2"

func TestOutputIsTheSameScalarAndSIMD(t *testing.T) {
	file, _ := encodeSeq(t, testOptions())
	sum := sha256.Sum256(file)
	if got := hex.EncodeToString(sum[:]); got != goldenWebM {
		t.Fatalf("output SHA-256 = %s, want %s (len %d)", got, goldenWebM, len(file))
	}
}
