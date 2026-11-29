package gpu

import "runtime"

// openBackendFn is replaced by the tests.
var openBackendFn = openBackend

// openBackend picks the platform's backend.
func openBackend() (backend, error) {
	switch runtime.GOOS {
	case "darwin":
		return openMetal()
	case "linux":
		return openVulkan()
	}
	return nil, ErrUnsupported
}
