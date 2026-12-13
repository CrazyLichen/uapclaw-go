package tree

import "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/shared"

// shared.go 对齐 shared.py：console 全局实例与通用术语表。

// console rich Console 全局实例（D-16-1-c 降级桩，恒 no-op）。
var console = shared.RichConsole{}

// genericTerms 通用停用词表（对齐 _GENERIC_TERMS，等价分组的词法过滤用）。
var genericTerms = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true,
	"at": true, "be": true, "by": true, "for": true, "from": true,
	"how": true, "if": true, "in": true, "into": true, "is": true,
	"it": true, "of": true, "on": true, "or": true, "that": true,
	"the": true, "this": true, "to": true, "tool": true, "tools": true,
	"use": true, "used": true, "using": true, "when": true, "with": true,
}
