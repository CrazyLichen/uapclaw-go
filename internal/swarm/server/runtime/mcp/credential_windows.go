//go:build windows

package mcp

import (
	"golang.org/x/sys/windows/registry"
)

// readWindowsMachineGuid 读 HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid。
// Python: _read_windows_machine_guid（credential.py:56-67）——失败返回空串。
func readWindowsMachineGuid() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, _, err := k.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	return trimSpaceStr(val)
}

// trimSpaceStr 局部 TrimSpace（避免跨文件重复 import strings）。
func trimSpaceStr(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}
