package attribution

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestOutputLanguageDirective_中文 测试 zh/cn 归一到中文指令。
func TestOutputLanguageDirective_中文(t *testing.T) {
	for _, lang := range []string{"zh", "cn", "ZH", " cn "} {
		assert.Contains(t, OutputLanguageDirective(lang), "中文")
	}
}

// TestOutputLanguageDirective_英文 测试其余语言归一到英文指令。
func TestOutputLanguageDirective_英文(t *testing.T) {
	assert.Contains(t, OutputLanguageDirective("en"), "English")
	assert.Contains(t, OutputLanguageDirective(""), "English")
	assert.Contains(t, OutputLanguageDirective("ja"), "English")
}
