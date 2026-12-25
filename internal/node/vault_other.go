//go:build !windows

package node

func systemVault() Vault { return nil }
