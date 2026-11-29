//go:build goexperiment.simd && !amd64

package upscale

import "simd"

// usePerm: the permute gather exists on amd64 only (easu_perm_amd64.go); here
// the scalar gather stays.
func usePerm(*easuVec) { _ = simd.BroadcastFloat32s(0) }
