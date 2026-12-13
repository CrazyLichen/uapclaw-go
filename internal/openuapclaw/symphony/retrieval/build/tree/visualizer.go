package tree

// visualizer.go 对齐 visualizer.py：树 HTML 可视化产物（D-S1：落码无消费方，
// build_config.generate_tree_html=False 默认路径不触发）。

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// GenerateHTML 生成树 HTML（对齐 generate_html：归一→统计→渲染→落盘）。
func GenerateHTML(treeDict map[string]any, outputPath string) error {
	payload := normalizeTreeForHTML(treeDict)
	stats := treeStatsForHTML(payload)
	htmlText := renderDocument(payload, stats)
	if dir := filepath.Dir(outputPath); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(outputPath, []byte(htmlText), 0o644)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// normalizeTreeForHTML 归一入口（对齐 _normalize_tree：children/skills 键
// 走递归形态，否则 legacy domains 形态）。
func normalizeTreeForHTML(treeDict map[string]any) map[string]any {
	if _, hasChildren := treeDict["children"]; hasChildren {
		return normalizeRecursiveNode(treeDict, 0)
	}
	if _, hasSkills := treeDict["skills"]; hasSkills {
		return normalizeRecursiveNode(treeDict, 0)
	}
	return normalizeLegacyTree(treeDict)
}

// normalizeRecursiveNode 递归归一（对齐 _normalize_recursive_node：叶技能
// 节点兼容 children 形态）。
func normalizeRecursiveNode(nodeDict map[string]any, depth int) map[string]any {
	if isLeafSkillNode(nodeDict) {
		return skillLeafFromNode(nodeDict)
	}
	var children []map[string]any
	if rawChildren, ok := nodeDict["children"].([]any); ok {
		for _, raw := range rawChildren {
			if m, ok := raw.(map[string]any); ok {
				children = append(children, normalizeRecursiveNode(m, depth+1))
			}
		}
	}
	var skillChildren []map[string]any
	if rawSkills, ok := nodeDict["skills"].([]any); ok {
		for _, raw := range rawSkills {
			if m, ok := raw.(map[string]any); ok {
				skillChildren = append(skillChildren, skillLeafForHTML(m))
			}
		}
	}
	nodeType := "category"
	if depth == 0 {
		nodeType = "root"
	}
	name := mapDefault(nodeDict, "name", mapDefault(nodeDict, "id", "category"))
	return map[string]any{
		"name":        name,
		"id":          mapDefault(nodeDict, "id", ""),
		"description": mapDefault(nodeDict, "description", ""),
		"type":        nodeType,
		"children":    append(children, skillChildren...),
	}
}

// isLeafSkillNode 叶技能节点判定（对齐 _is_leaf_skill_node）。
func isLeafSkillNode(nodeDict map[string]any) bool {
	nodeType := strings.ToLower(strings.TrimSpace(pyStr(mapDefault(nodeDict, "type", ""))))
	if nodeType == "leaf" || nodeType == "skill" {
		return true
	}
	rawChildren, _ := nodeDict["children"].([]any)
	hasChildren := len(rawChildren) > 0
	workerID := strings.TrimSpace(pyStr(mapDefault(nodeDict, "worker_id", "")))
	return !hasChildren && workerID != ""
}

// skillLeafFromNode 节点叶技能归一（对齐 _skill_leaf_from_node）。
func skillLeafFromNode(nodeDict map[string]any) map[string]any {
	workerID := strings.TrimSpace(pyStr(mapDefault(nodeDict, "worker_id", "")))
	nodeID := strings.TrimSpace(pyStr(pyFirstNonNil(mapDefaultNil(nodeDict, "id"), mapDefaultNil(nodeDict, "cid"))))
	name := mapDefault(nodeDict, "name", pyOr(workerID, pyOr(nodeID, "skill")))
	return map[string]any{
		"name":        name,
		"id":          pyOr(workerID, nodeID),
		"description": mapDefault(nodeDict, "description", ""),
		"type":        "skill",
		"meta": map[string]any{
			"github_url": mapDefault(nodeDict, "github_url", ""),
			"stars":      mapDefault(nodeDict, "stars", 0),
			"author":     mapDefault(nodeDict, "author", ""),
		},
		"children": []map[string]any{},
	}
}

// normalizeLegacyTree legacy domains 归一（对齐 _normalize_legacy_tree）。
func normalizeLegacyTree(treeDict map[string]any) map[string]any {
	root := map[string]any{"name": "Skills", "id": "root", "description": "", "type": "root", "children": []map[string]any{}}
	rootChildren := []map[string]any{}
	rawDomains, _ := treeDict["domains"].(map[string]any)
	for _, domainID := range pySortedKeysAny(rawDomains) {
		domainData, _ := rawDomains[domainID].(map[string]any)
		domainChildren := []map[string]any{}
		rawTypes, _ := domainData["types"].(map[string]any)
		for _, typeID := range pySortedKeysAny(rawTypes) {
			typeData, _ := rawTypes[typeID].(map[string]any)
			var typeChildren []map[string]any
			rawSkills, _ := typeData["skills"].([]any)
			for _, raw := range rawSkills {
				if m, ok := raw.(map[string]any); ok {
					typeChildren = append(typeChildren, skillLeafForHTML(m))
				}
			}
			domainChildren = append(domainChildren, map[string]any{
				"name":        mapDefault(typeData, "name", typeID),
				"id":          typeID,
				"description": mapDefault(typeData, "description", ""),
				"type":        "category",
				"children":    typeChildren,
			})
		}
		rootChildren = append(rootChildren, map[string]any{
			"name":        mapDefault(domainData, "name", domainID),
			"id":          domainID,
			"description": mapDefault(domainData, "description", ""),
			"type":        "domain",
			"children":    domainChildren,
		})
	}
	root["children"] = rootChildren
	return root
}

// skillLeafForHTML 技能叶归一（对齐 _skill_leaf）。
func skillLeafForHTML(skill map[string]any) map[string]any {
	return map[string]any{
		"name":        mapDefault(skill, "name", mapDefault(skill, "id", "skill")),
		"id":          mapDefault(skill, "id", ""),
		"description": mapDefault(skill, "description", ""),
		"type":        "skill",
		"meta": map[string]any{
			"github_url": mapDefault(skill, "github_url", ""),
			"stars":      mapDefault(skill, "stars", 0),
			"author":     mapDefault(skill, "author", ""),
		},
		"children": []map[string]any{},
	}
}

// treeStatsForHTML 树统计（对齐 _tree_stats）。
func treeStatsForHTML(root map[string]any) map[string]int {
	categoryCount := 0
	skillCount := 0
	maxDepth := 1
	var walk func(node map[string]any, depth int)
	walk = func(node map[string]any, depth int) {
		if depth > maxDepth {
			maxDepth = depth
		}
		if pyStr(mapDefault(node, "type", "")) == "skill" {
			skillCount++
			return
		}
		if depth > 1 {
			categoryCount++
		}
		if rawChildren, ok := node["children"].([]map[string]any); ok {
			for _, child := range rawChildren {
				walk(child, depth+1)
			}
		}
		if rawChildren, ok := node["children"].([]any); ok {
			for _, raw := range rawChildren {
				if m, ok := raw.(map[string]any); ok {
					walk(m, depth+1)
				}
			}
		}
	}
	walk(root, 1)
	return map[string]int{"categories": categoryCount, "skills": skillCount, "depth": maxDepth}
}

// renderDocument 渲染整页（对齐 _render_document）。
func renderDocument(root map[string]any, stats map[string]int) string {
	head := htmlHead()
	hero := heroMarkup(root, stats)
	treeSection := fmt.Sprintf(`<section class="tree">%s</section>`, renderNodeChildren(rootChildrenOf(root)))
	rawJSON, _ := json.MarshalIndent(root, "", "  ")
	rawSection := fmt.Sprintf(`<pre class="raw">%s</pre>`, html.EscapeString(string(rawJSON)))
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
%s
<body>
  <main>
    %s
    %s
    %s
  </main>
</body>
</html>`, head, hero, treeSection, rawSection)
}

// rootChildrenOf children 双形态取值。
func rootChildrenOf(root map[string]any) []map[string]any {
	if children, ok := root["children"].([]map[string]any); ok {
		return children
	}
	var out []map[string]any
	if raw, ok := root["children"].([]any); ok {
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

// renderNodeChildren 子节点渲染（对齐 _render_node_children）。
func renderNodeChildren(nodes []map[string]any) string {
	var sb strings.Builder
	for _, node := range nodes {
		sb.WriteString(renderNode(node))
	}
	return sb.String()
}

// renderNode 单节点渲染（对齐 _render_node：skill/article 与 details/summary
// 双形态，open 属性 root/domain 直开）。
func renderNode(node map[string]any) string {
	nodeType := html.EscapeString(pyStr(mapDefault(node, "type", "category")))
	name := html.EscapeString(pyStr(mapDefault(node, "name", "Unknown")))
	nodeID := html.EscapeString(pyStr(mapDefault(node, "id", "")))
	description := html.EscapeString(pyStr(mapDefault(node, "description", "")))
	children := rootChildrenOf(node)

	if pyStr(mapDefault(node, "type", "")) == "skill" {
		meta, _ := node["meta"].(map[string]any)
		var metaBits []string
		if author := pyStr(mapDefault(meta, "author", "")); author != "" {
			metaBits = append(metaBits, fmt.Sprintf("author: %s", html.EscapeString(author)))
		}
		if stars := pyStr(mapDefault(meta, "stars", 0)); stars != "" && stars != "0" {
			metaBits = append(metaBits, fmt.Sprintf("stars: %s", html.EscapeString(stars)))
		}
		if githubURL := pyStr(mapDefault(meta, "github_url", "")); githubURL != "" {
			url := html.EscapeString(githubURL)
			metaBits = append(metaBits, fmt.Sprintf(`<a href="%s" target="_blank" rel="noreferrer">source</a>`, url))
		}
		metaRow := ""
		if len(metaBits) > 0 {
			metaRow = fmt.Sprintf(`<div class="meta-row">%s</div>`, strings.Join(metaBits, " | "))
		}
		return fmt.Sprintf(`<article class="skill"><h4>%s</h4><p>%s</p>%s</article>`, name, description, metaRow)
	}

	openAttr := ""
	if nodeType == "root" || nodeType == "domain" {
		openAttr = " open"
	}
	descriptionHTML := ""
	if description != "" {
		descriptionHTML = fmt.Sprintf(`<p class="node-desc">%s</p>`, description)
	}
	childrenHTML := ""
	if len(children) > 0 {
		childrenHTML = fmt.Sprintf(`<div class="children">%s</div>`, renderNodeChildren(children))
	}
	return fmt.Sprintf(`<details%s><summary><span>%s</span><span class="node-meta">%s %s</span></summary>%s%s</details>`,
		openAttr, name, nodeType, nodeID, descriptionHTML, childrenHTML)
}

// heroMarkup 头部渲染（对齐 _hero_markup）。
func heroMarkup(root map[string]any, stats map[string]int) string {
	title := html.EscapeString(pyStr(mapDefault(root, "name", "Capability Tree")))
	statCards := fmt.Sprintf(
		`<div class="stat"><strong>%d</strong><span>Categories</span></div>`+
			`<div class="stat"><strong>%d</strong><span>Skills</span></div>`+
			`<div class="stat"><strong>%d</strong><span>Tree Depth</span></div>`,
		stats["categories"], stats["skills"], stats["depth"])
	return `<section class="hero"><h1>` + title + `</h1>` +
		`<p class="lede">Interactive browse view for the generated capability tree. ` +
		`Expand categories to inspect subtrees and leaf skills.</p>` +
		`<div class="stats">` + statCards + `</div></section>`
}

// htmlHead 页头（对齐 _html_head，CSS 逐字）。
func htmlHead() string {
	return `<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>Capability Tree</title>
  <style>
    :root {
      --bg: #f5efe4;
      --ink: #1b2a2f;
      --panel: rgba(255,255,255,0.86);
      --line: rgba(27,42,47,0.12);
      --accent: #0f766e;
      --accent-2: #9a3412;
      --skill: #164e63;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font-family: Georgia, "Times New Roman", serif;
      color: var(--ink);
      background:
        radial-gradient(circle at top left, rgba(15,118,110,0.12), transparent 30%),
        radial-gradient(circle at top right, rgba(154,52,18,0.10), transparent 28%),
        linear-gradient(180deg, #fbf7ef, var(--bg));
      min-height: 100vh;
    }
    main {
      max-width: 1100px;
      margin: 0 auto;
      padding: 40px 20px 72px;
    }
    .hero {
      background: var(--panel);
      border: 1px solid var(--line);
      border-radius: 24px;
      padding: 28px 28px 24px;
      box-shadow: 0 22px 60px rgba(27,42,47,0.08);
      backdrop-filter: blur(8px);
    }
    h1 {
      margin: 0 0 10px;
      font-size: clamp(2rem, 4vw, 3.3rem);
      line-height: 1.05;
    }
    .lede {
      margin: 0;
      max-width: 720px;
      font-size: 1.05rem;
      line-height: 1.6;
      color: rgba(27,42,47,0.82);
    }
    .stats {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
      gap: 12px;
      margin-top: 22px;
    }
    .stat {
      border: 1px solid var(--line);
      border-radius: 18px;
      padding: 14px 16px;
      background: rgba(255,255,255,0.72);
    }
    .stat strong {
      display: block;
      font-size: 1.5rem;
      color: var(--accent);
    }
    .tree {
      margin-top: 26px;
      display: grid;
      gap: 10px;
    }
    details {
      background: rgba(255,255,255,0.78);
      border: 1px solid var(--line);
      border-radius: 18px;
      padding: 0 14px 10px;
    }
    summary {
      list-style: none;
      cursor: pointer;
      padding: 14px 0;
      font-weight: 700;
      display: flex;
      align-items: baseline;
      gap: 10px;
    }
    summary::-webkit-details-marker { display: none; }
    .node-meta {
      font-size: 0.83rem;
      letter-spacing: 0.04em;
      text-transform: uppercase;
      color: rgba(27,42,47,0.55);
    }
    .node-desc {
      margin: 0 0 8px;
      color: rgba(27,42,47,0.84);
      line-height: 1.55;
    }
    .children {
      margin-left: 14px;
      padding-left: 14px;
      border-left: 2px solid var(--line);
      display: grid;
      gap: 10px;
    }
    .skill {
      border: 1px solid rgba(22,78,99,0.16);
      background: rgba(240,249,255,0.7);
      border-radius: 16px;
      padding: 12px 14px;
    }
    .skill h4 {
      margin: 0 0 6px;
      color: var(--skill);
      font-size: 1rem;
    }
    .skill p {
      margin: 0;
      line-height: 1.5;
      color: rgba(27,42,47,0.82);
    }
    .meta-row {
      margin-top: 8px;
      font-size: 0.88rem;
      color: rgba(27,42,47,0.66);
    }
    .raw {
      margin-top: 28px;
      background: rgba(16,24,40,0.92);
      color: #dce7ea;
      border-radius: 22px;
      padding: 18px;
      overflow: auto;
      font: 13px/1.5 Consolas, monospace;
    }
  </style>
</head>`
}

// pySortedKeysAny map[string]any 键序。
func pySortedKeysAny(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
