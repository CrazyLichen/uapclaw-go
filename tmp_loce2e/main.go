// tmp_loce2e 原文定位端到端实测驱动：真实 uapclaw 进程（bin/uapclaw app）+ WS 全链。
// 用法：go run ./tmp_loce2e <ws_port> <docs_dir>
// 链路：WS 拨号 /ws → kb.kb.create → kb.doc.upload 分帧 → upload_complete →
// kb.task.progress 轮询 → kb.chunk.list → locators_json 校验（quote 与真实解析文本交叉对拍）。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	kparser "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/parser"
)

// wsFrame WS 响应帧形状（B1 契约）
type wsFrame struct {
	OK      bool           `json:"ok"`
	Payload map[string]any `json:"payload"`
	Error   string         `json:"error"`
	Code    string         `json:"code"`
}

// locator 定位条目（对齐 SourceLocator json tag）
type locator struct {
	Type       string      `json:"type"`
	PageNo     int         `json:"page_no,omitempty"`
	LineBBoxes [][]float64 `json:"line_bboxes,omitempty"`
	Paragraph  int         `json:"paragraph,omitempty"`
	CharStart  int         `json:"char_start,omitempty"`
	CharEnd    int         `json:"char_end,omitempty"`
	Sheet      string      `json:"sheet,omitempty"`
	RowStart   int         `json:"row_start,omitempty"`
	RowEnd     int         `json:"row_end,omitempty"`
	Quote      string      `json:"quote,omitempty"`
}

// chunkItem kb.chunk.list 条目
type chunkItem struct {
	ID           string `json:"id"`
	ChunkType    string `json:"chunk_type"`
	Text         string `json:"text"`
	LocatorsJSON string `json:"locators_json"`
	StartAt      int    `json:"start_at,omitempty"`
	EndAt        int    `json:"end_at,omitempty"`
}

var conn *websocket.Conn
var reqSeq int
var kbID string

// wsRequest 发一元请求帧并等待同 id 响应（同 pdf_locators_gateway_test 纪律）
func wsRequest(id, method string, params map[string]any) *wsFrame {
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	payload, err := json.Marshal(req)
	if err != nil {
		panic(err)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		panic("WS 写失败: " + err.Error())
	}
	_ = conn.SetReadDeadline(time.Now().Add(120 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			panic("WS 读失败: " + err.Error())
		}
		var envelope map[string]any
		if err := json.Unmarshal(raw, &envelope); err != nil {
			continue
		}
		if t, _ := envelope["type"].(string); t != "res" && t != "response" && t != "" {
			continue
		}
		if envelope["id"] != id {
			continue
		}
		frame := &wsFrame{}
		_ = json.Unmarshal(raw, frame)
		if frame.Error == "" {
			if e, ok := envelope["error"].(string); ok {
				frame.Error = e
			}
		}
		return frame
	}
}

// sha256Hex 文件哈希
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// b64 base64 编码（分帧传输）
func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// ──────────────────────────── 主流程 ────────────────────────────

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: tmp_loce2e <ws_port> <docs_dir>")
		os.Exit(2)
	}
	wsPort := os.Args[1]
	docsDir := os.Args[2]

	var err error
	conn, _, err = websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%s/ws", wsPort), nil)
	if err != nil {
		panic("WS 拨号失败: " + err.Error())
	}
	defer func() { _ = conn.Close() }()

	embedURL := os.Getenv("LOC_E2E_EMBED_URL")
	if embedURL == "" {
		embedURL = "http://127.0.0.1:19071"
	}

	// 1. 建 KB（每次运行独立 ID，避免历史数据/去重干扰）
	kbID = fmt.Sprintf("loc-e2e-%d", time.Now().UnixNano())
	resp := wsRequest("create", "kb.kb.create", map[string]any{
		"id": kbID, "name": "定位实测库", "type": "document",
		"config_json": fmt.Sprintf(`{"embedding":{"provider":"openai","model_name":"m","base_url":"%s","api_key":"k"}}`, embedURL),
	})
	if !resp.OK {
		panic("kb.kb.create 失败: " + resp.Error + " code=" + resp.Code)
	}

	files := []string{"big.txt", "big.md", "big.docx", "big.pdf", "big.xlsx"}
	if real := os.Getenv("LOC_E2E_REAL"); real != "" {
		files = []string{"gpt3.pdf", "bug65649.docx", "gpt3.md"}
	}
	if only := os.Getenv("LOC_E2E_ONLY"); only != "" {
		files = []string{only}
	}
	report := map[string]any{}
	for _, name := range files {
		res := uploadAndValidate(docsDir, name)
		report[name] = res
	}
	out, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(out))
}

// uploadAndValidate 单文档全链：上传→轮询→chunk list→定位校验
func uploadAndValidate(docsDir, name string) map[string]any {
	res := map[string]any{"doc": name}
	data, err := os.ReadFile(filepath.Join(docsDir, name))
	if err != nil {
		res["error"] = err.Error()
		return res
	}
	res["size"] = len(data)

	up := wsRequest("up-"+name, "kb.doc.upload", map[string]any{
		"kb_id": kbID, "file_name": name,
		"size": len(data), "file_hash": sha256Hex(data),
	})
	if !up.OK {
		res["error"] = "kb.doc.upload: " + up.Error + " code=" + up.Code
		return res
	}
	upload := up.Payload["upload"].(map[string]any)
	uploadID := upload["upload_id"].(string)
	resolved := upload["resolved_path"].(string)

	const frameSize = 512 * 1024
	for off := 0; off < len(data); off += frameSize {
		end := off + frameSize
		if end > len(data) {
			end = len(data)
		}
		fr := wsRequest(fmt.Sprintf("chunk-%s-%d", name, off), "kb.file.upload_chunk", map[string]any{
			"upload_id": uploadID, "resolved_path": resolved,
			"target_rel_path": "loc_e2e/" + name,
			"data":            b64(data[off:end]), "final": end >= len(data),
		})
		if !fr.OK {
			res["error"] = fmt.Sprintf("分帧 %d: %s", off, fr.Error)
			return res
		}
	}
	done := wsRequest("complete-"+name, "kb.file.upload_complete", map[string]any{"upload_id": uploadID})
	if !done.OK {
		res["error"] = "upload_complete: " + done.Error
		return res
	}

	// 先经 kb.doc.list 按 file_name 定位本文件的 doc_id（多文档同 KB 时任务按 doc_id 精确匹配）
	var wantDocID string
	lr0 := wsRequest("doclist-"+name, "kb.doc.list", map[string]any{"kb_id": kbID, "offset": 0, "limit": 1000})
	if lr0.OK {
		docs, _ := lr0.Payload["docs"].([]any)
		for _, d := range docs {
			dm, _ := d.(map[string]any)
			if fn, _ := dm["file_name"].(string); fn == name {
				wantDocID, _ = dm["id"].(string)
			}
		}
	}

	// 轮询任务终态（大文档解析慢，上限 10 分钟）
	var docID string
	deadline := time.Now().Add(10 * time.Minute)
	status := ""
	for time.Now().Before(deadline) {
		pr := wsRequest(fmt.Sprintf("prog-%s-%d", name, time.Now().UnixNano()), "kb.task.progress", map[string]any{"kb_id": kbID})
		if pr.OK {
			tasks, _ := pr.Payload["tasks"].([]any)
			for _, t := range tasks {
				tm, _ := t.(map[string]any)
				id, _ := tm["doc_id"].(string)
				if wantDocID != "" && id != wantDocID {
					continue
				}
				docID = id
				st, _ := tm["status"].(string)
				if st == "completed" || st == "failed" {
					status = st
					break
				}
			}
		}
		if status != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	res["task_status"] = status
	res["doc_id"] = docID
	if status == "failed" {
		res["error"] = "解析任务失败"
		return res
	}
	if status == "" {
		res["error"] = "轮询超时"
		return res
	}

	// chunk list
	lr := wsRequest("list-"+name, "kb.chunk.list", map[string]any{
		"kb_id": kbID, "doc_id": docID, "offset": 0, "limit": 200000,
	})
	if !lr.OK {
		res["error"] = "kb.chunk.list: " + lr.Error + " code=" + lr.Code
		return res
	}
	chunksRaw, _ := lr.Payload["chunks"].([]any)
	res["chunk_count"] = len(chunksRaw)
	res["list_total"] = lr.Payload["total"]

	// 定位校验
	parsedText := parsedSourceText(docsDir, name)
	typeCounts := map[string]int{}
	located, notLocated, bad := 0, 0, 0
	quoteInSrc, quoteFallback := 0, 0
	badSamples := []string{}
	for _, cr := range chunksRaw {
		cm, _ := cr.(map[string]any)
		var item chunkItem
		b, _ := json.Marshal(cm)
		_ = json.Unmarshal(b, &item)
		typeCounts[item.ChunkType]++
		locs := parseLocators(item.LocatorsJSON)
		if len(locs) == 0 {
			// txt/md 的 char_range 落 StartAt/EndAt 列，单独看
			if item.StartAt > 0 || item.EndAt > 0 {
				located++
			} else {
				notLocated++
			}
			continue
		}
		located++
		inSrc, badMsg := validateLocator(locs, parsedText, item.Text)
		if inSrc {
			quoteInSrc++
		} else {
			quoteFallback++
		}
		if badMsg != "" {
			bad++
			if len(badSamples) < 5 {
				badSamples = append(badSamples, badMsg)
			}
		}
	}
	res["types"] = typeCounts
	res["located"] = located
	res["not_located"] = notLocated
	res["quote_in_source"] = quoteInSrc
	res["quote_chunk_fallback"] = quoteFallback
	res["bad_locators"] = bad
	if len(badSamples) > 0 {
		res["bad_samples"] = badSamples
	}
	return res
}

// parseLocators 容错解析 locators_json
func parseLocators(raw string) []locator {
	if raw == "" {
		return nil
	}
	var out []locator
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// validateLocator 校验单 chunk 定位条目。返回 (quote 是否命中源解析文本, 错误信息)。
// 结构边界非法返回错误；quote 缺失不算错误（char_range/sheet 等锚型可无 quote）。
func validateLocator(locs []locator, srcText, chunkText string) (bool, string) {
	inSrc := false
	for _, l := range locs {
		q := strings.TrimSpace(l.Quote)
		if q == "" {
			continue
		}
		if srcText != "" && strings.Contains(srcText, q) {
			inSrc = true
			continue
		}
		if strings.Contains(chunkText, q) {
			continue // quote 与 chunk 正文自洽，但未对上源解析文本（单独计数）
		}
		return false, fmt.Sprintf("quote 不在源文本: type=%s page=%d para=%d char=[%d,%d) quote=%q",
			l.Type, l.PageNo, l.Paragraph, l.CharStart, l.CharEnd, truncate(q, 60))
	}
	// 结构边界校验
	for _, l := range locs {
		switch l.Type {
		case "paragraph":
			if l.Paragraph <= 0 {
				return inSrc, "paragraph 锚非正"
			}
		case "page":
			if l.PageNo <= 0 {
				return inSrc, "page 锚非正"
			}
		case "char_range":
			if l.CharEnd <= l.CharStart {
				return inSrc, "char_range 区间非法"
			}
		}
	}
	return inSrc, ""
}

// parsedSourceText 用生产解析链取源文本（quote 交叉对拍基准）
func parsedSourceText(docsDir, name string) string {
	parser, err := kparser.NewAutoParser(nil, nil)
	if err != nil {
		return ""
	}
	docs, err := parser.Parse(context.TODO(), filepath.Join(docsDir, name))
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, d := range docs {
		b.WriteString(d.Text)
		b.WriteString("\n")
	}
	return b.String()
}

// ──────────────────────────── 工具 ────────────────────────────

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
