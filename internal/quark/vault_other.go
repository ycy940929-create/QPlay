//go:build !windows

package quark

// Keep sessions in memory when Windows user-scoped DPAPI isn't available.
func newSessionVault(dir string) sessionVault { return nil }
