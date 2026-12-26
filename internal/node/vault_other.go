//go:build !windows

package node

func systemVault() Vault { return nil }

func MachineVault() Vault { return nil }
