package ttse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// safeCatalogDirRe 合法类目子目录名正则。
// Python: catalog.py _SAFE_DIR
var safeCatalogDirRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ──────────────────────────── 导出函数 ────────────────────────────

// CatalogDir 返回持有 bank.json 的目录（默认 `.`）。
// Python: catalog.py:25-29 catalog_dir
func CatalogDir(storePath string) string {
	path := strings.TrimSpace(storePath)
	dir := filepath.Dir(path)
	if path == "" || dir == "" {
		return "."
	}
	return dir
}

// RenderCatalogMarkdown 渲染按类目条数的目录清单。
// Python: catalog.py:39-58 render_catalog_markdown
func RenderCatalogMarkdown(counts map[string]int, categories []Category) string {
	byID := CategoryByID(categories)
	lines := []string{
		"# 经验目录",
		"",
		"按类目的经验条数，不是 FACT/TIP 正文。正文用 `ttse_consult` 取回。",
		"",
	}
	anyRow := false
	for _, cid := range CategoryIDs(categories) {
		n := counts[cid]
		if n <= 0 {
			continue
		}
		anyRow = true
		name := cid
		if payload, ok := byID[cid]; ok && payload.Name != "" {
			name = payload.Name
		}
		lines = append(lines, "- `"+cid+"` — "+name+" ("+strconv.Itoa(n)+")")
	}
	if !anyRow {
		lines = append(lines, "(empty)")
	}
	return strings.Join(lines, "\n") + "\n"
}

// ProjectCatalog 重写 bank 同级的 CATALOG.md/index.json/by_cat/*。
// best-effort：失败仅告警，不向诱导调用方抛错。
// Python: catalog.py:61-103 project_catalog
func ProjectCatalog(store *TTSERecordStore) {
	if store == nil || store.Config() == nil {
		return
	}
	storePath := strings.TrimSpace(store.Config().StorePath)
	if storePath == "" {
		return
	}
	root := CatalogDir(storePath)
	if err := os.MkdirAll(root, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
		return
	}
	counts := store.CatalogCounts()
	catalogMD := RenderCatalogMarkdown(counts, nil)
	if err := os.WriteFile(filepath.Join(root, "CATALOG.md"), []byte(catalogMD), 0o644); err != nil {
		logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
		return
	}
	indexPayload := map[string]any{"counts": map[string]int{}}
	if info, err := os.Stat(storePath); err == nil {
		indexPayload["updated_at"] = float64(info.ModTime().UnixNano()) / 1e9
	} else {
		indexPayload["updated_at"] = nil
	}
	positiveCounts := map[string]int{}
	for cid, n := range counts {
		if n > 0 {
			positiveCounts[cid] = n
		}
	}
	indexPayload["counts"] = positiveCounts
	encoded, err := json.MarshalIndent(indexPayload, "", " ")
	if err != nil {
		logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
		return
	}
	if err := os.WriteFile(filepath.Join(root, "index.json"), encoded, 0o644); err != nil {
		logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
		return
	}
	byCat := filepath.Join(root, "by_cat")
	if err := os.MkdirAll(byCat, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
		return
	}
	liveDirs := map[string]bool{}
	for cid, n := range counts {
		if n <= 0 {
			continue
		}
		safe := safeCategoryID(cid)
		liveDirs[safe] = true
		catDir := filepath.Join(byCat, safe)
		if err := os.MkdirAll(catDir, 0o755); err != nil {
			logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
			return
		}
		facts, tips := store.RecordsForCategory(cid)
		body := buildSectionFromMaps(facts, tips)
		if body == "" {
			body = "(empty)\n"
		}
		if err := os.WriteFile(filepath.Join(catDir, "SUMMARY.md"), []byte(body), 0o644); err != nil {
			logger.Warn(logComponent).Err(err).Str("root", root).Msg("[TTSERail] catalog projection failed")
			return
		}
	}
	if entries, err := os.ReadDir(byCat); err == nil {
		for _, entry := range entries {
			path := filepath.Join(byCat, entry.Name())
			if entry.IsDir() && !liveDirs[entry.Name()] {
				_ = os.RemoveAll(path)
			}
		}
	}
	logger.Info(logComponent).Str("path", root).Interface("counts", positiveCounts).Msg("[TTSERail] catalog projected")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// safeCategoryID 归一化并返回可作目录名的类目 id（非法归 other）。
// Python: catalog.py:32-36 _safe_category_id
func safeCategoryID(category string) string {
	cid := NormalizeCategory(category)
	if safeCatalogDirRe.MatchString(cid) {
		return cid
	}
	return OtherCategory
}

// buildSectionFromMaps 将记录 map 列表转 RuleRecord 并渲染非 retrieved 节。
func buildSectionFromMaps(facts, tips []map[string]any) string {
	toRules := func(records []map[string]any) []RuleRecord {
		out := make([]RuleRecord, 0, len(records))
		for _, record := range records {
			out = append(out, RuleRecord{Text: getString(record, "text"), Count: getInt(record, "count")})
		}
		return out
	}
	return BuildSectionText(toRules(facts), toRules(tips), false, "")
}
