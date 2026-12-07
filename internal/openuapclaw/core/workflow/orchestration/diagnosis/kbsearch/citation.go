package kbsearch

import (
	"fmt"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// RenderCitations 结论引用溯源渲染（31.5 spec §4）：方案整段提交尾部附"参考来源"分节。
//
//   - 历史库命中：`[历史工单 {ticket_no}] {title}`；ticket_no 缺失降级 problem_id
//     （settle 案例台账自由键回灌，enrich.go 31.5x——工单号语义同源）；title 缺失
//     降级只出编号行
//   - 业务库命中：`[业务文档 {doc_name}] {section_path}`；doc_name 缺失降级
//     file_name（chunkMetaEnrichProvider 富化键，kb_service.go）——两键同源，
//     历史遗留双键名兼容；小节缺失只出文档行
//   - 双向全无可渲染行 → 空串（不出现空"参考来源"节）
//
// 数据源：检索结果 metadata（节点装配层由 kbadmin 台账回查 doc_id → title/locators
// 灌入 metadata，30.3 source_locators 基建）；返回值按历史在前、业务在后排列。
func RenderCitations(hist, biz []common.RetrievalResult) string {
	var lines []string
	for _, r := range hist {
		ticket := metaStr(r.Metadata, "ticket_no")
		if ticket == "" {
			ticket = metaStr(r.Metadata, "problem_id")
		}
		if ticket == "" {
			continue
		}
		title := metaStr(r.Metadata, "title")
		if title != "" {
			lines = append(lines, fmt.Sprintf("[历史工单 %s] %s", ticket, title))
		} else {
			lines = append(lines, fmt.Sprintf("[历史工单 %s]", ticket))
		}
	}
	for _, r := range biz {
		name := metaStr(r.Metadata, "doc_name")
		if name == "" {
			name = metaStr(r.Metadata, "file_name")
		}
		if name == "" {
			continue
		}
		section := metaStr(r.Metadata, "section_path")
		if section != "" {
			lines = append(lines, fmt.Sprintf("[业务文档 %s] %s", name, section))
		} else {
			lines = append(lines, fmt.Sprintf("[业务文档 %s]", name))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "参考来源：\n" + strings.Join(lines, "\n")
}

// metaStr metadata 字符串键安全取值
func metaStr(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
