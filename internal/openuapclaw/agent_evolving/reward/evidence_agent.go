package reward

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// Rounds 取证 agent 的模型轮数；无时间上限，取证步由它约束（evidence_agent.py:34）。
	Rounds = 4
	// Summary browser 检查结果给 agent 看的字符数（evidence_agent.py:35）。
	Summary = 1500
	// ShownLimit read/python：agent 要的整段返回（evidence_agent.py:36 SHOWN）。
	ShownLimit = CheckOutput + 1500
	// IdleHint 连续空跑 run_checks 的提示阈值（evidence_agent.py:37）。
	IdleHint = 2
	// IdleStop 连续空跑的停止阈值（evidence_agent.py:38）。
	IdleStop = 4
	// ShownImages 每批给 agent 看的截图数（evidence_agent.py:39）。
	ShownImages = 2
	// MaxImages 交给判定者的每维度最新截图数（evidence_agent.py:40）。
	MaxImages = 16
	// BatchDone 一次 run_checks 批跑完的日志行（evidence_agent.py:369）。
	BatchDone = "evidence batch done"
	// WarningPrefix 原样显示在归因进度里的告警前缀（evidence_agent.py:372）。
	WarningPrefix = "warning: "
	// AgentRestarts 断连后取证 agent 重启次数（evidence_agent.py:370）。
	AgentRestarts = 1
)

// ──────────────────────────── 全局变量 ────────────────────────────

// limitReachedRe agent-core 的轮限文案（evidence_agent.py:43）。
var limitReachedRe = regexp.MustCompile(`(?i)max(imum)?[ _-]*iterations?`)

// restartableRe 可重启的连接类失败（evidence_agent.py:371）。
var restartableRe = regexp.MustCompile(`(?i)connection|disconnect|reset|timed? ?out|incomplete|stream error|5\d\d|overloaded`)

// evidenceIDRe 合法的证据 id 形态（evidence_agent.py:225）。
var evidenceIDRe = regexp.MustCompile(`^c\d+$`)

// toolByField 模型漏写 "tool" 时按字段推断（evidence_agent.py:45）。
var toolByField = []struct{ Field, Tool string }{{"actions", "browser"}, {"page", "browser"}, {"code", "python"}, {"path", "read"}}

// ──────────────────────────── 结构体 ────────────────────────────

// EvidenceError 取证 agent 无法产出可用证据（evidence_agent.py:65-66）。
type EvidenceError struct{ Message string }

// Error 实现 error 接口。
func (e *EvidenceError) Error() string { return e.Message }

// EvidenceRunner 取证 agent 的运行面（evidence_agent.py:375 run_agent 的装配缝；
// harness 装配随引擎批在 attribution 侧完成，偏差 D-22.10a-3）。
type EvidenceRunner interface {
	// RunRound 驱动一次取证 agent 会话（evidence_agent.py:375 run_agent 装配缝）：
	// run 为本次检查簿记（装配层把 RunChecks/ReadEvidence 注册成取证工具），
	// seed 为首轮消息载荷，turns 为本轮模型轮数上限，already 为已跑检查的行。
	// 返回 agent 报告的失败文本（无失败为空）；stop 关闭时中止本轮并判定已收集
	// 的证据（evidence_agent.py:399-406）。
	RunRound(ctx context.Context, run *EvidenceRun, seed map[string]any, turns int, already []map[string]any, stop <-chan struct{}) string
}

// Prefetched 取证前已跑完的检查（pipeline 默认浏览；evidence_agent.py:433）。
type Prefetched struct {
	Check map[string]any
	Facts map[string]any
	Shots [][2]string
}

// EvidenceFor 证据聚合结果（evidence_agent.py:431 返回值元素）。
type EvidenceFor struct {
	// Facts 该维度名下的检查事实（按检查序）
	Facts []map[string]any
	// Images 该维度的最新截图（至多 MaxImages）
	Images [][2]string
}

// resultEntry 一次检查的结果记录（evidence_agent.py:124 results 元素）。
type resultEntry struct {
	ID       string
	Criteria []string
	Request  map[string]any
	Facts    map[string]any
	Row      map[string]any
	Labelled [][2]string
}

// EvidenceRun 本次 reward 跑过的检查：结果存 folder，按服务的维度分拣
// （evidence_agent.py:118-129）。
type EvidenceRun struct {
	IDs        []string
	ctx        map[string]any
	folder     string
	log        func(string)
	results    []*resultEntry
	images     map[string][][2]string
	nextNumber int
	mu         sync.Mutex
	seen       map[string]*resultEntry
	stopCh     chan struct{}
	stopOnce   sync.Once
	idle       int
}

// NewEvidenceRun 构造（evidence_agent.py:121-129）。
func NewEvidenceRun(criteria []map[string]any, evidenceCtx map[string]any, folder string, log func(string)) *EvidenceRun {
	ids := make([]string, 0, len(criteria))
	for _, c := range criteria {
		ids = append(ids, stringOf(c["id"]))
	}
	images := map[string][][2]string{}
	for _, id := range ids {
		images[id] = nil
	}
	return &EvidenceRun{
		IDs: ids, ctx: evidenceCtx, folder: folder, log: log,
		images: images, nextNumber: 1,
		seen:   map[string]*resultEntry{},
		stopCh: make(chan struct{}),
	}
}

// Stop 停止信号（evidence_agent.py:129 run.stop）。
func (r *EvidenceRun) Stop() <-chan struct{} { return r.stopCh }

// ──────────────────────────── 导出函数 ────────────────────────────

// WithTool 模型漏写 tool 时按字段补齐（evidence_agent.py:55-62）。
func WithTool(check map[string]any) map[string]any {
	if stringOf(check["tool"]) != "" {
		return check
	}
	for _, pair := range toolByField {
		if _, ok := check[pair.Field]; ok {
			filled := map[string]any{}
			for k, v := range check {
				filled[k] = v
			}
			filled["tool"] = pair.Tool
			return filled
		}
	}
	return check
}

// CheckKey 判定两次检查相同的键（簿记字段除外；重复不再跑）
// （evidence_agent.py:91-94）。Go map 无序——按键排序后序列化。
func CheckKey(check map[string]any) string {
	keys := make([]string, 0, len(check))
	for k := range check {
		if k != "criteria" && k != "note" && k != "claims" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	ordered := map[string]any{}
	for _, k := range keys {
		ordered[k] = check[k]
	}
	data, _ := json.Marshal(ordered)
	return string(data)
}

// DoneLine 一次完成检查的日志行；规则内不跑的写 "skipped: <why>"
// （evidence_agent.py:97-101）。
func DoneLine(rid string, serves []string, facts map[string]any) string {
	why := ""
	if skipped := stringOf(facts["skipped"]); skipped != "" {
		why = "skipped: " + skipped
	} else if failed := CheckFailed(facts); failed != "" {
		why = failed
	}
	line := fmt.Sprintf("evidence %s (%s) for %s", rid, stringOf(facts["tool"]), strings.Join(serves, ", "))
	if why != "" {
		line += ": " + Clip(why, 120)
	}
	return line
}

// CheckFailed 检查是否没产出证据（跑不了/被跳过/超时）（evidence_agent.py:104-106）。
func CheckFailed(facts map[string]any) string {
	for _, key := range []string{"could_not_run", "skipped", "timed_out"} {
		value := facts[key]
		if value == nil {
			continue
		}
		if s, ok := value.(string); ok {
			if s != "" {
				return s
			}
			continue
		}
		if _, isBool := value.(bool); isBool {
			continue
		}
		return fmt.Sprint(value) // timed_out 等非字符串真值
	}
	return ""
}

// ResultRow 新检查结果在 agent 眼中的形态（evidence_agent.py:109-115）。
func ResultRow(rid string, serves []string, facts map[string]any, labelled [][2]string) map[string]any {
	exitOK := true
	switch code := facts["exit_code"].(type) {
	case int:
		exitOK = code == 0
	case float64:
		exitOK = int(code) == 0
	}
	limit := Summary
	if stringOf(facts["tool"]) != "browser" {
		limit = ShownLimit
	}
	data, _ := json.Marshal(Shown(facts))
	labels := make([]string, 0, len(labelled))
	for _, pair := range labelled {
		labels = append(labels, pair[0])
	}
	return map[string]any{
		"id": rid, "criteria": anySliceOf(serves), "tool": facts["tool"],
		"ok":          CheckFailed(facts) == "" && exitOK,
		"result":      Clip(decodeUTF8Replace(data), limit),
		"screenshots": anySliceOf(labels),
		"full":        "read_evidence id=" + rid,
	}
}

// Gather 一个 DeepAgent 为所有维度收集证据（evidence_agent.py:431-483）。prefetched
// 为取证前已跑完的检查（默认浏览），服务所有维度。模型连接中途被断开框架不会
// 重试（输出已流出），故带着已跑检查重启一次；再失败就按已收集的判定。
func Gather(ctx context.Context, criteria []map[string]any, evidenceCtx map[string]any, runner EvidenceRunner, log func(string), rounds int, prefetched []Prefetched) (map[string]EvidenceFor, error) {
	tmp, err := os.MkdirTemp("", "reward_evidence_")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	folder := filepath.Join(tmp, "evidence")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return nil, err
	}
	run := NewEvidenceRun(criteria, evidenceCtx, folder, log)
	for _, item := range prefetched {
		run.AddDone(item.Check, item.Facts, item.Shots)
	}
	seed := map[string]any{}
	if planInput, ok := evidenceCtx["plan_input"].(map[string]any); ok {
		for k, v := range planInput {
			seed[k] = v
		}
	}
	seeing := evidenceCtx["seeing"] == true
	seed["seeing_screenshots"] = seeing
	criteriaPayload := make([]any, 0, len(criteria))
	for _, c := range criteria {
		claims := make([]any, 0, len(anyItems(c["claims"])))
		for i, rawClaim := range anyItems(c["claims"]) {
			claim, _ := rawClaim.(map[string]any)
			level := "floor"
			if l := stringOf(claim["level"]); l != "" {
				level = l
			}
			claims = append(claims, map[string]any{
				"index": float64(i), "text": stringOf(claim["text"]), "level": level})
		}
		criteriaPayload = append(criteriaPayload, map[string]any{
			"id": stringOf(c["id"]), "name": stringOf(c["name"]), "kind": stringOf(c["kind"]),
			"claims": claims})
	}
	seed["criteria"] = criteriaPayload

	failure := ""
	for attempt := 0; attempt <= AgentRestarts; attempt++ {
		already := []map[string]any{}
		for _, r := range run.results {
			already = append(already, r.Row)
		}
		turns := rounds
		if attempt > 0 {
			turns = rounds / 2
			if turns < 2 {
				turns = 2
			}
		}
		seed["limits"] = map[string]any{"rounds": float64(turns)}
		if len(already) > 0 {
			alreadyAny := make([]any, 0, len(already))
			for _, row := range already {
				alreadyAny = append(alreadyAny, row)
			}
			seed["already_run"] = alreadyAny
		}
		failure = runner.RunRound(ctx, run, seed, turns, already, run.Stop())
		if limitReachedRe.MatchString(failure) { // 轮限是正常停止（evidence_agent.py:454-456）
			if log != nil {
				log(fmt.Sprintf("evidence agent stopped at the %d-round limit after %d check(s)", turns, len(run.results)))
			}
			failure = ""
		}
		if failure == "" || !restartableRe.MatchString(failure) {
			break
		}
		if attempt < AgentRestarts {
			if log != nil {
				log(WarningPrefix + fmt.Sprintf("取证时模型连接中断（%s），带着已完成的 %d 项检查重新开始取证。",
					Clip(failure, 120), len(run.results)))
			}
		} else if run.hasUsableResult() {
			if log != nil {
				log(WarningPrefix + fmt.Sprintf("取证时模型连接再次中断（%s），按已完成的 %d 项检查判定。",
					Clip(failure, 120), len(run.results)))
			}
			failure = ""
		}
	}
	if failure != "" { // agent 把模型错误报在流里而不是抛出：响亮地失败
		return nil, &EvidenceError{Message: fmt.Sprintf("Reward evidence failed while running the evidence agent "+
			"(after %d check(s)): %s", len(run.results), failure)}
	}
	if len(run.results) == 0 {
		material, _ := evidenceCtx["plan_input"].(map[string]any)
		work, _ := material["workspace"].(map[string]any)
		if strings.TrimSpace(stringOf(material["final_reply"])) != "" && len(anyItems(work["files"])) == 0 {
			if log != nil {
				log("text-only reply supplied directly; evidence agent requested no additional check")
			}
			out := map[string]EvidenceFor{}
			for _, id := range run.IDs {
				out[id] = EvidenceFor{}
			}
			return out, nil
		}
		return nil, &EvidenceError{Message: "Reward evidence failed: the evidence agent ran no check, so no usable reward " +
			"can be given (the model may not call tools)"}
	}
	if !run.hasUsableResult() {
		return nil, &EvidenceError{Message: "Reward evidence failed: every check failed to execute; " +
			"check errors are not evidence of product defects"}
	}
	var missing []string
	for _, id := range run.IDs {
		if len(run.EvidenceFor(id).Facts) == 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 && log != nil {
		log(fmt.Sprintf("no check served: %s (judged from the files and the reply)", strings.Join(missing, ", ")))
	}
	out := map[string]EvidenceFor{}
	for _, id := range run.IDs {
		out[id] = run.EvidenceFor(id)
	}
	return out, nil
}

// ──────────────────────────── EvidenceRun 方法 ────────────────────────────

// RunOne 跑一次检查并记录（evidence_agent.py:131-139）。错误转为 could_not_run
// 证据，供 agent 修正。
func (r *EvidenceRun) RunOne(number int, check map[string]any) {
	check = WithTool(check)
	serves := r.filterServes(check)
	facts, shots, err := RunCheck(check, stringOf(r.ctx["root"]), toStrSlice(r.ctx["tools"]), number, context.Background())
	if err != nil {
		facts = map[string]any{"tool": check["tool"], "note": stringOf(check["note"]),
			"could_not_run": Clip("Error: "+err.Error(), 400)}
		shots = nil
	}
	r.record(number, check, serves, facts, shots)
}

// AddDone 取证前已跑完的检查：照常保存并服务所有维度，计为已跑
// （evidence_agent.py:141-153）。
func (r *EvidenceRun) AddDone(check, facts map[string]any, shots [][2]string) map[string]any {
	r.mu.Lock()
	number := r.nextNumber
	r.nextNumber++
	r.mu.Unlock()
	rid, serves, facts2, labelled := r.record(number, check, append([]string{}, r.IDs...), facts, shots)
	r.mu.Lock()
	r.seen[CheckKey(check)] = r.byIDLocked(rid)
	r.mu.Unlock()
	if r.log != nil {
		r.log(DoneLine(rid, serves, facts2))
		r.log(BatchDone)
	}
	return ResultRow(rid, serves, facts2, labelled)
}

// RunChecks run_checks 工具实现（evidence_agent.py:177-218）：一批检查逐个跑，
// 重复检查直接引用已有结果；空转按 Stalled 计数。Python 用 asyncio 并发跑
// （gather），Go 侧检查为子进程/浏览器操作、并发收益不改变结果语义，按序执行
// （偏差随 D-22.10a-3 语境登记）。
func (r *EvidenceRun) RunChecks(checksList any) map[string]any {
	list, ok := checksList.([]any)
	if !ok || len(list) == 0 {
		return mergeMaps(map[string]any{"action_error": "checks must be a non-empty list of check objects"}, r.stalled(false))
	}
	type pendingEntry struct {
		id    string
		fresh bool
	}
	var pending []pendingEntry
	r.mu.Lock()
	for _, raw := range list {
		check, _ := raw.(map[string]any)
		if check == nil {
			check = map[string]any{}
		}
		check = WithTool(check)
		key := CheckKey(check)
		if _, repeat := r.seen[key]; !repeat {
			// 先占号再跑（Python 先 create_task 再 gather；Go 顺序执行）
			number := r.nextNumber
			r.nextNumber++
			r.seen[key] = &resultEntry{ID: fmt.Sprintf("c%d", number)}
			pending = append(pending, pendingEntry{id: r.seen[key].ID, fresh: true})
			r.mu.Unlock()
			r.RunOne(number, check)
			r.mu.Lock()
		} else {
			pending = append(pending, pendingEntry{id: r.seen[key].ID, fresh: false})
		}
	}
	r.mu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	rows := []any{}
	shots := [][2]string{}
	for _, p := range pending {
		entry := r.byIDLocked(p.id)
		if entry == nil || entry.Facts == nil {
			continue
		}
		rows = append(rows, ResultRow(entry.ID, entry.Criteria, entry.Facts, entry.Labelled))
		shots = append(shots, entry.Labelled...)
		if r.log != nil {
			r.log(DoneLine(entry.ID, entry.Criteria, entry.Facts))
		}
	}
	if len(pending) > 0 && r.log != nil && pending[0].fresh {
		r.log(BatchDone)
	}
	out := map[string]any{"results": rows}
	for k, v := range r.stalledLocked(len(pending) > 0 && pending[0].fresh) {
		out[k] = v
	}
	if r.ctx["seeing"] == true && len(shots) > 0 {
		tail := shots
		if len(tail) > ShownImages {
			tail = tail[len(tail)-ShownImages:]
		}
		multimodal := []any{}
		for _, pair := range tail {
			multimodal = append(multimodal, map[string]any{
				"type": "image", "data_url": DataURL(pair[1]),
				"source": "reward check", "source_path": pair[0]})
		}
		out["multimodal"] = multimodal
	}
	return out
}

// ReadEvidence read_evidence 工具实现：读已存结果不算空转（evidence_agent.py:220-221）。
func (r *EvidenceRun) ReadEvidence(evidenceID string, pattern string, start, count int) map[string]any {
	return r.readSaved(evidenceID, pattern, start, count)
}

// readSaved 分页/模式读取已存结果（evidence_agent.py:223-237）。
func (r *EvidenceRun) readSaved(evidenceID, pattern string, start, count int) map[string]any {
	if !evidenceIDRe.MatchString(evidenceID) {
		return map[string]any{"action_error": fmt.Sprintf("no saved result %q; use an id returned by run_checks", evidenceID)}
	}
	path := filepath.Join(r.folder, evidenceID+".txt")
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{"action_error": fmt.Sprintf("no saved result %q; use an id returned by run_checks", evidenceID)}
	}
	lines := strings.Split(string(data), "\n")
	var body []string
	if pattern != "" {
		re2, err := regexp.Compile(`(?i)` + pattern)
		if err != nil {
			return map[string]any{"action_error": fmt.Sprintf("bad pattern or line numbers: %v", err)}
		}
		for i, line := range lines {
			if re2.MatchString(line) {
				body = append(body, fmt.Sprintf("%d: %s", i+1, line))
				if len(body) >= 60 {
					break
				}
			}
		}
	} else {
		if start < 1 {
			start = 1
		}
		if count < 1 {
			count = 80
		}
		if count > 200 {
			count = 200
		}
		lo := start - 1
		hi := lo + count
		if hi > len(lines) {
			hi = len(lines)
		}
		for i := lo; i < hi; i++ {
			body = append(body, fmt.Sprintf("%d: %s", i+1, lines[i]))
		}
	}
	text := strings.Join(body, "\n")
	if text == "" {
		text = "(no line matches)"
	}
	return map[string]any{"id": evidenceID, "lines": len(lines), "text": Clip(text, 6000)}
}

// EvidenceFor 某维度名下的检查事实与最新截图（evidence_agent.py:239-241）。
func (r *EvidenceRun) EvidenceFor(cid string) EvidenceFor {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := []*resultEntry{}
	for _, entry := range r.results {
		if contains(entry.Criteria, cid) {
			rows = append(rows, entry)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		return intOf(rows[i].Facts["check"]) < intOf(rows[j].Facts["check"])
	})
	facts := make([]map[string]any, 0, len(rows))
	for _, entry := range rows {
		facts = append(facts, entry.Facts)
	}
	images := r.images[cid]
	if len(images) > MaxImages {
		images = images[len(images)-MaxImages:]
	}
	return EvidenceFor{Facts: facts, Images: images}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// record 保存检查 number：文件、按维度的图片、结果条目（evidence_agent.py:155-164）。
func (r *EvidenceRun) record(number int, check map[string]any, serves []string, facts map[string]any, shots [][2]string) (string, []string, map[string]any, [][2]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rid := fmt.Sprintf("c%d", number)
	labelled := make([][2]string, 0, len(shots))
	for _, pair := range shots {
		labelled = append(labelled, [2]string{fmt.Sprintf("check %d, %s", number, pair[0]), pair[1]})
	}
	full := map[string]any{"check": float64(number)}
	for k, v := range facts {
		full[k] = v
	}
	_ = os.WriteFile(filepath.Join(r.folder, rid+".txt"),
		[]byte(readable(check, serves, full, labelled)), 0o644)
	for _, cid := range serves {
		r.images[cid] = append(r.images[cid], labelled...)
	}
	entry := &resultEntry{ID: rid, Criteria: serves, Request: check, Facts: full, Labelled: labelled,
		Row: ResultRow(rid, serves, full, labelled)}
	r.results = append(r.results, entry)
	return rid, serves, full, labelled
}

// stalled 空转计数与停止（evidence_agent.py:166-175）。
func (r *EvidenceRun) stalled(hasNew bool) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stalledLocked(hasNew)
}

// stalledLocked 已持锁的空转计数。
func (r *EvidenceRun) stalledLocked(hasNew bool) map[string]any {
	if hasNew {
		r.idle = 0
	} else {
		r.idle++
	}
	if r.idle >= IdleStop {
		if r.log != nil {
			r.log(fmt.Sprintf("evidence agent stopped: %d tool calls in a row without a new check", r.idle))
		}
		r.stopOnce.Do(func() { close(r.stopCh) })
	}
	if r.idle >= IdleHint {
		return map[string]any{"stop": "No new evidence in your last tool calls. Stop now: reply in one line without a tool call."}
	}
	return map[string]any{}
}

// hasUsableResult 是否有非失败且退出码正常的检查（evidence_agent.py:462/477）。
func (r *EvidenceRun) hasUsableResult() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.results {
		if CheckFailed(entry.Facts) == "" && exitCodeUsable(entry.Facts["exit_code"]) {
			return true
		}
	}
	return false
}

// byIDLocked 已持锁的按 id 查找。
func (r *EvidenceRun) byIDLocked(rid string) *resultEntry {
	for _, entry := range r.results {
		if entry.ID == rid {
			return entry
		}
	}
	return nil
}

// filterServes check 的 criteria 过滤到本轮维度；全不在则服务全部
// （evidence_agent.py:133）。
func (r *EvidenceRun) filterServes(check map[string]any) []string {
	serves := []string{}
	for _, raw := range anyItems(check["criteria"]) {
		if cid := stringOf(raw); contains(r.IDs, cid) {
			serves = append(serves, cid)
		}
	}
	if len(serves) == 0 {
		serves = append([]string{}, r.IDs...)
	}
	return serves
}

// Shown agent 看到的检查形态：不回显它自己写的代码/动作（evidence_agent.py:244-252）。
func Shown(facts map[string]any) map[string]any {
	shownMap := map[string]any{}
	for k, v := range facts {
		if k != "code" {
			shownMap[k] = v
		}
	}
	if actions, ok := shownMap["actions"].([]any); ok {
		cleaned := make([]any, 0, len(actions))
		for _, raw := range actions {
			if a, ok := raw.(map[string]any); ok {
				step := map[string]any{}
				for k, v := range a {
					if k != "action" {
						step[k] = v
					}
				}
				cleaned = append(cleaned, step)
			} else {
				cleaned = append(cleaned, raw)
			}
		}
		shownMap["actions"] = cleaned
	}
	return shownMap
}

// readable 已存检查结果的纯文本形态（evidence_agent.py:255-266）。
func readable(check map[string]any, serves []string, facts map[string]any, labelled [][2]string) string {
	checkJSON, _ := json.Marshal(check)
	labels := make([]string, 0, len(labelled))
	for _, pair := range labelled {
		labels = append(labels, pair[0])
	}
	lines := []string{
		fmt.Sprintf("check: %s", decodeUTF8Replace(checkJSON)),
		fmt.Sprintf("criteria: %s", strings.Join(serves, ", ")),
		fmt.Sprintf("screenshots: %s", strings.Join(labels, ", ")),
	}
	for _, key := range sortedMapKeys(facts) {
		value := facts[key]
		text, ok := value.(string)
		if !ok {
			data, _ := json.MarshalIndent(value, "", " ")
			text = decodeUTF8Replace(data)
		}
		if strings.Contains(text, "\n") {
			lines = append(lines, "--- "+key+" ---", text)
		} else {
			lines = append(lines, fmt.Sprintf("%s: %s", key, text))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// sortedMapKeys 键排序（Python dict 保插入序，Go 侧排序保证确定）。
func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mergeMaps 两表合并。
func mergeMaps(base, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// exitCodeUsable 退出码 0 或缺失（None）算可用（evidence_agent.py:112）。
func exitCodeUsable(value any) bool {
	switch code := value.(type) {
	case nil:
		return true
	case int:
		return code == 0
	case float64:
		return int(code) == 0
	}
	return true
}

// toStrSlice []any → []string。
func toStrSlice(value any) []string {
	out := []string{}
	for _, item := range anyItems(value) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ──────────────────────────── 工具规格（装配层消费） ────────────────────────────

// EvidenceToolSpec 取证工具的装配规格（evidence_agent.py:269-317 evidence_tools
// 的 Go 等价：schema 保留 JSON 形态，由装配层扁平化为 Param，偏差 D-22.10-14）。
type EvidenceToolSpec struct {
	// Name 工具名
	Name string
	// Description 描述
	Description string
	// InputParams 入参 JSON schema
	InputParams map[string]any
	// Invoke 调用（args 键与 schema properties 对齐）
	Invoke func(args map[string]any) map[string]any
}

// EvidenceToolSpecs 两个取证工具：run_checks / read_evidence（tool 参数名
// "id" 对齐 evidence_agent.py:297-300）。
func EvidenceToolSpecs(run *EvidenceRun) []EvidenceToolSpec {
	return []EvidenceToolSpec{
		{
			Name: "run_checks",
			Description: "Run several checks at once, in parallel. Put every check that does not depend on another one's " +
				"result into the same call. Each check is one object as described in the instructions, with " +
				"\"criteria\": the ids of the criteria it gives evidence for.",
			InputParams: map[string]any{"type": "object", "properties": map[string]any{
				"checks": map[string]any{"type": "array", "items": map[string]any{
					"type": "object", "required": []string{"tool", "criteria"},
					"properties": map[string]any{
						"tool":     map[string]any{"type": "string"},
						"criteria": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}}}},
				"required": []string{"checks"}},
			Invoke: func(args map[string]any) map[string]any { return run.RunChecks(args["checks"]) },
		},
		{
			Name:        "read_evidence",
			Description: "Read a saved check result in part: lines from `start`, or the lines matching `pattern`.",
			InputParams: map[string]any{"type": "object", "properties": map[string]any{
				"id":      map[string]any{"type": "string"},
				"pattern": map[string]any{"type": "string"},
				"start":   map[string]any{"type": "integer"},
				"count":   map[string]any{"type": "integer"}},
				"required": []string{"id"}},
			Invoke: func(args map[string]any) map[string]any {
				return run.ReadEvidence(stringOf(args["id"]), stringOf(args["pattern"]),
					intOf(args["start"]), intOf(args["count"]))
			},
		},
	}
}
