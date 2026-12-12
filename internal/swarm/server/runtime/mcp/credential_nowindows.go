//go:build !windows

package mcp

// readWindowsMachineGuid 非 Windows 平台恒空串。
// Python: _read_windows_machine_guid 的 ImportError 分支（credential.py:66-67）。
func readWindowsMachineGuid() string { return "" }
