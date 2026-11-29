package gpu

import "runtime"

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
