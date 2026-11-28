//go:build !darwin && !linux

package core

// readPlatformID has no source on this platform; MachineID falls back to a
// random ID kept in local state.
func readPlatformID() string { return "" }
