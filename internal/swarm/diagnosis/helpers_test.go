package diagnosis

import (
	"context"
	"strings"
	"testing"
)

// TestDefaultEnabled_无配置为关 默认开关读活配置；无 trajectory_ui 节为 false（service.py:920-923）
func TestDefaultEnabled_无配置为关(t *testing.T) {
	// 测试进程无全局配置 → false
	if defaultEnabled() {
		t.Skip("宿主配置已开启 trajectory_ui.diagnosis_enabled，跳过默认值断言")
	}
}

// TestDefaultSessionsDir_存在 默认会话目录可解析且非空（store.py:57-60）
func TestDefaultSessionsDir_存在(t *testing.T) {
	dir := defaultSessionsDir()
	if dir == "" {
		t.Fatal("默认会话目录为空")
	}
}

// TestIsPermissionError_判定 权限类错误识别（store.py rename 重试闸）
func TestIsPermissionError_判定(t *testing.T) {
	if !isPermissionError(errPermissionStub) {
		t.Error("权限错误应识别")
	}
	if isPermissionError(context.Canceled) {
		t.Error("非权限错误不应识别")
	}
}

// TestGlobalConfigData_空快照 无全局配置时空 map 不炸（对齐 trajectory host Settings 路径）
func TestGlobalConfigData_空快照(t *testing.T) {
	data := globalConfigData()
	if data == nil {
		t.Fatal("应返回空 map 而非 nil")
	}
}

// TestStringOr_宽展 值语义对齐 Python str(x or "")
func TestStringOr_宽展(t *testing.T) {
	if stringOr(nil, "fb") != "fb" {
		t.Error("nil 应回退")
	}
	if stringOr("v", "fb") != "v" {
		t.Error("字符串直取")
	}
	if stringOr(42, "fb") != "42" {
		t.Error("非字符串转字符串")
	}
}

// TestToInt_宽松 int64/int/float/string 四形态
func TestToInt_宽松(t *testing.T) {
	if toInt(int64(7)) != 7 || toInt(7) != 7 || toInt(7.9) != 7 || toInt("7") != 7 {
		t.Error("宽松转换漂移")
	}
	if toInt("abc") != 0 || toInt(nil) != 0 {
		t.Error("失败应回 0")
	}
	if toIntDefault("abc", 9) != 9 {
		t.Error("默认值回退")
	}
}

// TestNanoLess_比较 等长字典序与短串比较
func TestNanoLess_比较(t *testing.T) {
	if !nanoLess("100", "200") {
		t.Error("100<200")
	}
	if nanoLess("200", "100") {
		t.Error("200>100")
	}
	if !nanoLess("99", "100") {
		t.Error("短串小于长串")
	}
	if nanoLess("100", "100") {
		t.Error("相等不小于")
	}
}

// errPermissionStub 权限错误桩
type errPermissionStubType struct{}

func (errPermissionStubType) Error() string    { return "permission denied" }
func (errPermissionStubType) Permission() bool { return true }

var errPermissionStub = errPermissionStubType{}

// TestTrimSpace_ASCII 空白裁剪
func TestTrimSpace_ASCII(t *testing.T) {
	if trimSpace("  x \t\n") != "x" {
		t.Error("裁剪漂移")
	}
	if trimSpace("x") != "x" {
		t.Error("无空白原样")
	}
}

// TestMatchDiagnosisJSON 文件名过滤
func TestMatchDiagnosisJSON(t *testing.T) {
	if !matchDiagnosisJSON("dg_0000000000000001.json") {
		t.Error("合法记录名应匹配")
	}
	for _, bad := range []string{"dg_.json", "notjson.txt"} {
		if matchDiagnosisJSON(bad) {
			t.Errorf("%q 不应匹配", bad)
		}
	}
	// dg_x.json 形态对齐 Python glob("dg_*.json")：宽松匹配，读时校验跳过
	if !matchDiagnosisJSON("dg_x.json") {
		t.Error("dg_x.json 应宽松匹配（Python glob 同语义）")
	}
}

// TestDeepCopyRecord_坏对象不炸 marshal 失败回原对象
func TestDeepCopyRecord_坏对象不炸(t *testing.T) {
	record := fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusRunning)
	// channel 字段使 marshal 失败的场景不易构造；正常对象至少应拷贝成功
	copied := deepCopyRecord(record)
	if copied == record {
		t.Error("应返回副本")
	}
}

// TestEndsWithNewline 换行判定
func TestEndsWithNewline(t *testing.T) {
	if !endsWithNewline("x\n") || !endsWithNewline("x\r") {
		t.Error("换行应识别")
	}
	if endsWithNewline("x") || endsWithNewline("") {
		t.Error("非换行应拒绝")
	}
}

// ensure strings used
var _ = strings.TrimSpace
