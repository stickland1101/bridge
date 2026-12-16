//go:build !windows

package selfuninstall

// cleanupPlatform is a no-op outside Windows. The generic token/env/enroll
// cleanup already makes the endpoint unable to re-authenticate; Linux/container
// unit removal remains an operator action (documented in the lane report).
func cleanupPlatform(Options, func(string, ...any)) error { return nil }
