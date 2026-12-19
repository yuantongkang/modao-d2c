//go:build (!darwin || !cgo) && !windows

package modao

func newPlatformGoGPU() (goGPUBackend, GoGPUInfo) {
	return nil, GoGPUInfo{
		Enabled:   false,
		Available: false,
		Backend:   "cpu",
	}
}
