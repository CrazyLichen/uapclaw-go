package reward

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp" // webp 解码注册（MODEL_FORMATS 之一）
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// PageCode 浏览器里"用"的作品源码：跑而不是读（checks.py:21）。
	PageCode = ".html,.htm,.js,.mjs,.css"
	// Origin 本地 http origin（checks.py:26）。
	Origin = "http://reward-product.local/"
	// MaxWaitMs 每次 browser 检查的总 wait 上限（checks.py:29）。
	MaxWaitMs = 60000
	// CdnSeconds 下载一个钉死 CDN 文件的超时（checks.py:34）。
	CdnSeconds = 60
	// PageLoadMs 页面到达 DOMContentLoaded 的时限（checks.py:37）。
	PageLoadMs = 60000
	// ProbeSeconds 单个探针脚本时限（checks.py:42）。
	ProbeSeconds = 20
	// BrowserCheckSeconds 一次完整 browser 检查时限（checks.py:43）。
	BrowserCheckSeconds = 240
	// PythonSeconds python 检查时限（checks.py:45）。
	PythonSeconds = 60
	// CheckOutput 单次检查输出保留的字符数（checks.py:47）。
	CheckOutput = 6000
)

// ImageSuffixes 图片后缀（checks.py:242）。
var ImageSuffixes = []string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp"}

// PictureSide 发给模型的图片最长边（像素）（checks.py:243）。
const PictureSide = 1600

// PictureBytes 超过此大小的图片文件先缩再发（checks.py:244）。
const PictureBytes = 3_000_000

// ──────────────────────────── 全局变量 ────────────────────────────

// pageCodeSet PageCode 的集合形态。
var pageCodeSet = map[string]bool{}

// imageSuffixSet 图片后缀集合。
var imageSuffixSet = map[string]bool{}

// digitSplitRe natural 排序的数字切分（checks.py:250）。
var digitSplitRe = regexp.MustCompile(`(\d+)`)

// init 初始化本包的查找表与默认值。
func init() {
	for _, ext := range strings.Split(PageCode, ",") {
		pageCodeSet[ext] = true
	}
	for _, ext := range ImageSuffixes {
		imageSuffixSet[ext] = true
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// PictureData 图片文件转为可直接给模型的 (base64, "WxH")：小且格式可收就用
// 原文件，否则转最长边 PictureSide 的 JPEG（checks.py:253-271）。非图片报错。
func PictureData(path string) (string, string, error) {
	data := mustRead(path)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", "", err
	}
	size := fmt.Sprintf("%dx%d", cfg.Width, cfg.Height)
	needsShrink := len(data) > PictureBytes || cfg.Width > PictureSide || cfg.Height > PictureSide ||
		(format != "png" && format != "jpeg" && format != "gif" && format != "webp")
	if needsShrink {
		picture, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return "", "", err
		}
		shrunk := shrinkImage(picture)
		buffer := &bytes.Buffer{}
		if err := jpeg.Encode(buffer, shrunk, &jpeg.Options{Quality: 85}); err != nil {
			return "", "", err
		}
		data = buffer.Bytes()
	}
	return base64Of(data), size, nil
}

// PictureOrNone PictureData 的不可用图片返回 nil 变体（checks.py:274-281）。
func PictureOrNone(path string) (string, string) {
	data, size, err := PictureData(path)
	if err != nil {
		return "", ""
	}
	return data, size
}

// ImageViews 交付图片文件的 [(label, base64)]：直接读文件（不开浏览器），按
// natural 序排，非图片文件跳过（checks.py:284-296）。
func ImageViews(paths []string, maxImages int) [][2]string {
	sorted := append([]string{}, paths...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := naturalKey(sorted[i]), naturalKey(sorted[j])
		return naturalLess(a, b)
	})
	shots := [][2]string{}
	for _, path := range sorted {
		if len(shots) >= maxImages {
			break
		}
		if found, label := PictureOrNone(path); found != "" {
			shots = append(shots, [2]string{filepath.Base(path), found})
			_ = label
		}
	}
	return shots
}

// AvailableTools 本轮可用的检查工具（checks.py:299-308）：read/python 恒在；
// 作品含 .html/.htm 时必须有 Chrome（chromedp），否则整次报错拒评。
// 环境增强（偏差 D-22.10a-2）：python3 缺失时裁掉 python 工具并告警，上游假设
// 宿主机必有 python。
func AvailableTools(root string, config map[string]any, warn func(string)) ([]string, error) {
	tools := []string{"read"}
	if _, err := exec.LookPath("python3"); err != nil {
		if warn != nil {
			warn("python3 未安装，本轮不提供 python 检查工具（偏差 D-22.10a-2 环境增强）")
		}
	} else {
		tools = append(tools, "python")
	}
	hasPage := false
	_ = filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if !strings.Contains(filepath.ToSlash(path), "/"+InputsDir+"/") {
			ext := strings.ToLower(filepath.Ext(path))
			if ext == ".html" || ext == ".htm" {
				hasPage = true
			}
		}
		return nil
	})
	if hasPage {
		if !browserAvailable() {
			return nil, fmt.Errorf("The work has web pages, and judging them needs playwright: " +
				"pip install 'openjiuwen[reward-browser]' && playwright install chromium")
		}
		tools = append(tools, "browser")
	}
	return tools, nil
}

// RunCheck 在工作区运行一次检查（checks.py:399-463 run_check）。返回
// (facts, screenshots)；检查本身无法运行时报错。
func RunCheck(check map[string]any, root string, tools []string, number int, ctx context.Context) (map[string]any, [][2]string, error) {
	tool := stringOf(check["tool"])
	facts := map[string]any{"tool": tool, "note": stringOf(check["note"])}
	if !contains(tools, tool) {
		facts["skipped"] = fmt.Sprintf("tool %q is not available in this run", tool)
		if tool == "read_evidence" {
			facts["skipped"] = facts["skipped"].(string) + "; read_evidence is its own tool, not a check"
		}
		return facts, nil, nil
	}
	switch tool {
	case "read":
		return runReadCheck(check, root, tools, facts)
	case "python":
		return runPythonCheck(check, root, number, facts)
	case "browser":
		return runBrowserCheck(check, root, facts, ctx)
	}
	facts["skipped"] = fmt.Sprintf("unknown tool %q", tool)
	return facts, nil, nil
}

// WholeLines 编号行按整行装到 CheckOutput 为止，绝不切半行（checks.py:385-396）。
func WholeLines(numbered [][2]any) string {
	out := []string{}
	size := 0
	for _, pair := range numbered {
		number := intOf(pair[0])
		line := stringOf(pair[1])
		row := fmt.Sprintf("%d: %s", number, line)
		if len(out) > 0 && size+len(row)+1 > CheckOutput {
			break
		}
		runes := []rune(row)
		if len(runes) > CheckOutput {
			row = string(runes[:CheckOutput])
		}
		out = append(out, row)
		size += len(row) + 1
	}
	return strings.Join(out, "\n")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// checkEnvironment python 检查的环境：封死代理出口，检查无法意外联网
// （checks.py:357-362）。
func checkEnvironment() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 && !strings.Contains(strings.ToLower(parts[0]), "proxy") {
			env[parts[0]] = parts[1]
		}
	}
	env["HTTP_PROXY"] = "http://127.0.0.1:9"
	env["HTTPS_PROXY"] = "http://127.0.0.1:9"
	env["PYTHONIOENCODING"] = "utf-8"
	env["PYTHONDONTWRITEBYTECODE"] = "1"
	return env
}

// runProcess 跑子进程并限时（checks.py:365-382 run_process）。超时 kill 并返回
// timed_out 形态。
func runProcess(arguments []string, cwd string, seconds int, temp string) map[string]any {
	env := checkEnvironment()
	if temp != "" {
		env["TMPDIR"], env["TEMP"], env["TMP"] = temp, temp, temp
	}
	cmd := exec.Command(arguments[0], arguments[1:]...)
	cmd.Dir = cwd
	cmd.Env = mapToEnv(env)
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Start(); err != nil {
		return map[string]any{"exit_code": nil, "stdout": "", "stderr": err.Error()}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		return map[string]any{
			"exit_code": cmd.ProcessState.ExitCode(),
			"stdout":    Clip(decodeUTF8Replace(out.Bytes()), CheckOutput),
			"stderr":    Clip(decodeUTF8Replace(errBuf.Bytes()), CheckOutput/2),
		}
	case <-ctxTimeout(seconds).Done():
		_ = cmd.Process.Kill()
		<-done
		return map[string]any{"exit_code": nil, "timed_out": seconds, "stdout": "", "stderr": ""}
	}
}

// runReadCheck read 检查（checks.py:406-443）。
func runReadCheck(check map[string]any, root string, tools []string, facts map[string]any) (map[string]any, [][2]string, error) {
	if stringOf(check["path"]) == "" {
		facts["skipped"] = `read needs a "path"; a saved result is read with the read_evidence tool`
		return facts, nil, nil
	}
	path, err := Inside(root, stringOf(check["path"]))
	if err != nil {
		return nil, nil, err
	}
	if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
		names := []string{}
		_ = filepath.Walk(path, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() {
				rel, _ := filepath.Rel(path, p)
				names = append(names, filepath.ToSlash(rel))
			}
			return nil
		})
		sort.Strings(names)
		if len(names) > 200 {
			names = names[:200]
		}
		facts["path"], facts["output"] = stringOf(check["path"]), "folder; files:\n"+strings.Join(names, "\n")
		return facts, nil, nil
	}
	ext := strings.ToLower(filepath.Ext(path))
	if contains(tools, "browser") && pageCodeSet[ext] {
		facts["skipped"] = "the source of a page is not read: use the page in the browser; find the names " +
			"a probe needs with a probe (Object.keys(window), the page's buttons)"
		return facts, nil, nil
	}
	if imageSuffixSet[ext] {
		data, size := PictureOrNone(path)
		if data == "" {
			facts["path"], facts["output"] = stringOf(check["path"]), "not a readable picture"
			return facts, nil, nil
		}
		facts["path"], facts["picture"] = stringOf(check["path"]), size
		facts["output"] = fmt.Sprintf("picture file (%s); the Judge sees it as a picture", size)
		return facts, [][2]string{{"file " + stringOf(check["path"]), data}}, nil
	}
	text := ExtractText(filepath.Base(path), mustRead(path))
	if text == "" {
		text = "[binary file]"
	}
	lines := strings.Split(text, "\n")
	if pattern := stringOf(check["pattern"]); pattern != "" {
		re2, err := regexp.Compile(`(?i)` + pattern)
		if err != nil {
			return nil, nil, err
		}
		contextLines := intOf(check["context"])
		if contextLines < 0 {
			contextLines = 0
		}
		if contextLines > 5 {
			contextLines = 5
		}
		hits := []int{}
		for i, line := range lines {
			if re2.MatchString(line) {
				hits = append(hits, i)
				if len(hits) >= 60 {
					break
				}
			}
		}
		shown := map[int]bool{}
		for _, i := range hits {
			lo := i - contextLines
			if lo < 0 {
				lo = 0
			}
			hi := i + contextLines
			if hi >= len(lines) {
				hi = len(lines) - 1
			}
			for j := lo; j <= hi; j++ {
				shown[j] = true
			}
		}
		indices := sortedInts(shown)
		numbered := make([][2]any, 0, len(indices))
		for _, j := range indices {
			numbered = append(numbered, [2]any{j + 1, lines[j]})
		}
		body := WholeLines(numbered)
		facts["matches"] = len(hits)
		if body != "" && strings.Count(body, "\n")+1 < len(indices) {
			facts["cut"] = "too many matches to show; narrow the pattern"
		}
		if body == "" {
			body = "(no line matches)"
		}
		facts["path"], facts["output"] = stringOf(check["path"]), body
		return facts, nil, nil
	}
	start := intOf(check["start"])
	if start < 1 {
		start = 1
	}
	count := intOf(check["count"])
	if count < 1 {
		count = 200
	}
	if count > 400 {
		count = 400
	}
	end := start - 1 + count
	if end > len(lines) {
		end = len(lines)
	}
	numbered := make([][2]any, 0, end-start+1)
	for i := start; i <= end; i++ {
		numbered = append(numbered, [2]any{i, lines[i-1]})
	}
	body := WholeLines(numbered)
	last := start - 1
	if body != "" {
		last = start + strings.Count(body, "\n")
	}
	facts["path"], facts["lines"] = stringOf(check["path"]), fmt.Sprintf("%d-%d of %d", start, last, len(lines))
	facts["output"] = body
	return facts, nil, nil
}

// GuardPrefix python 检查的守卫脚本（checks.py:315-354 GUARD，一比一；D-22.10a-5）。
const GuardPrefix = `
import os, sys
def _real(p):
    try:
        return os.path.realpath(os.fsdecode(p))
    except Exception:
        return ""
_script = sys.argv[1]
_HERE = [_real(os.getcwd()), _real(os.path.dirname(_script))]
_READ = _HERE + [_real(p) for p in {sys.prefix, sys.base_prefix, sys.exec_prefix, *sys.path} if p] + [
    "/usr", "/lib", "/lib64", "/etc/localtime", "/etc/ssl", "/dev/null", "/dev/urandom", "/proc/self",
    "/System/Library", "/Library/Frameworks", "/opt/homebrew", "/private/var/db/timezone"]
def _inside(p, roots):
    p = _real(p)
    return bool(p) and any(p == r or p.startswith(r.rstrip(os.sep) + os.sep) for r in roots if r)
_DENY = ("subprocess.Popen", "os.system", "os.exec", "os.spawn", "os.posix_spawn", "os.fork", "os.forkpty",
         "os.kill", "os.killpg", "pty.spawn", "socket.connect", "socket.bind", "socket.sendto", "socket.sendmsg",
         "ctypes.dlopen", "ctypes.dlsym", "ctypes.cdata", "webbrowser.open", "sys.addaudithook")
_CHANGE = ("os.remove", "os.rmdir", "os.mkdir", "os.chmod", "os.chown", "os.truncate", "os.utime", "os.link",
           "os.symlink", "shutil.rmtree", "shutil.copyfile", "shutil.move")
_WRITE = os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_APPEND | os.O_TRUNC
def _guard(event, args):
    if event.startswith(_DENY):
        raise PermissionError(f"reward check: {event} is not allowed in a check")
    if event == "open" and args and isinstance(args[0], (str, bytes, os.PathLike)):
        path, mode, flags = (list(args) + [None, None])[:3]
        writing = any(c in (mode or "") for c in "wax+") or bool((flags or 0) & _WRITE)
        if not _inside(path, _HERE if writing else _READ):
            raise PermissionError(f"reward check: {'writing' if writing else 'reading'} {path} is not allowed")
    elif event in ("os.listdir", "os.scandir") and args and args[0] is not None and not _inside(args[0], _READ):
        raise PermissionError(f"reward check: listing {args[0]} is not allowed")
    elif event == "os.rename" or event.startswith(_CHANGE):
        for p in [a for a in args[:2] if isinstance(a, (str, bytes, os.PathLike))]:
            if not _inside(p, _HERE):
                raise PermissionError(f"reward check: changing {p} is not allowed")
import runpy
sys.argv = sys.argv[1:]
sys.addaudithook(_guard)
runpy.run_path(_script, run_name="__main__")
`

// runPythonCheck python 检查（checks.py:444-454）：脚本放工作区外，`python -I
// -c GUARD script` 在沙盒 cwd 里跑 60 秒限时。
func runPythonCheck(check map[string]any, root string, number int, facts map[string]any) (map[string]any, [][2]string, error) {
	python, err := exec.LookPath("python3")
	if err != nil {
		return nil, nil, err
	}
	folder, err := os.MkdirTemp("", "reward_check_")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	script := filepath.Join(folder, fmt.Sprintf("check_%d.py", number))
	if err := os.WriteFile(script, []byte(stringOf(check["code"])), 0o644); err != nil {
		return nil, nil, err
	}
	result := runProcess([]string{python, "-I", "-c", GuardPrefix, script}, root, PythonSeconds, folder)
	facts["code"] = Clip(stringOf(check["code"]), 3000)
	for k, v := range result {
		facts[k] = v
	}
	return facts, nil, nil
}

// runBrowserCheck browser 检查（checks.py:455-461；实现在 checks_browser.go）。
func runBrowserCheck(check map[string]any, root string, facts map[string]any, ctx context.Context) (map[string]any, [][2]string, error) {
	page, err := Inside(root, stringOf(check["page"]))
	if err != nil {
		return nil, nil, err
	}
	result, shots, stuck, err := runExperiment(page, check, ctx)
	if err != nil {
		if isTimeoutErr(err) {
			facts["page"], facts["timed_out"] = stringOf(check["page"]), BrowserCheckSeconds
			return facts, nil, nil
		}
		return nil, nil, err
	}
	facts["page"] = stringOf(check["page"])
	for k, v := range result {
		facts[k] = v
	}
	if stuck != "" {
		facts["page_stuck"] = stuck
	}
	return facts, shots, nil
}

// ──────────────────────────── 通用小函数 ────────────────────────────

// ctxTimeout 限时 context（runProcess 的 asyncio.wait_for 等价）。
func ctxTimeout(seconds int) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	_ = cancel // 进程在 select 超时分支显式 kill；计时器自然释放
	return ctx
}

// anyItems any → []any（非切片返回空）。
func anyItems(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	return nil
}

// contains 工具表包含判断。
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// sortedInts 键排序。
func sortedInts(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// intOf any → int（缺省 0）。
func intOf(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	}
	return 0
}

// floatOf 把任意值转成浮点数。
func floatOf(value any) float64 {
	switch v := value.(type) {
	case int:
		return float64(v)
	case float64:
		return v
	}
	return 0
}

// mapToEnv 环境表转 KEY=VALUE 切片。
func mapToEnv(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// base64Of 字节转 base64 字符串。
func base64Of(data []byte) string {
	const charset = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var out strings.Builder
	for i := 0; i < len(data); i += 3 {
		var b [3]byte
		copy(b[:], data[i:])
		n := uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
		out.WriteByte(charset[n>>18&0x3F])
		out.WriteByte(charset[n>>12&0x3F])
		if i+1 < len(data) {
			out.WriteByte(charset[n>>6&0x3F])
		} else {
			out.WriteByte('=')
		}
		if i+2 < len(data) {
			out.WriteByte(charset[n&0x3F])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}

// naturalKey natural 排序键（文本/数字交替）。
func naturalKey(path string) []any {
	parts := digitSplitRe.Split(path, -1)
	nums := digitSplitRe.FindAllString(path, -1)
	keys := []any{}
	for i, part := range parts {
		keys = append(keys, strings.ToLower(part))
		if i < len(nums) {
			if n, err := strconv.Atoi(nums[i]); err == nil {
				keys = append(keys, n)
			} else {
				keys = append(keys, nums[i])
			}
		}
	}
	return keys
}

// naturalLess 键比较。
func naturalLess(a, b []any) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		ai, aok := a[i].(int)
		bi, bok := b[i].(int)
		if aok && bok {
			if ai != bi {
				return ai < bi
			}
			continue
		}
		as, bs := fmt.Sprint(a[i]), fmt.Sprint(b[i])
		if as != bs {
			return as < bs
		}
	}
	return len(a) < len(b)
}

// shrinkImage 等比缩到最长边 PictureSide（checks.py:266-267 thumbnail）。
func shrinkImage(src image.Image) image.Image {
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= PictureSide && h <= PictureSide {
		return src
	}
	scale := float64(PictureSide) / float64(maxInt(w, h))
	nw, nh := maxInt(1, int(float64(w)*scale)), maxInt(1, int(float64(h)*scale))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		for x := 0; x < nw; x++ {
			sx := bounds.Min.X + x*w/nw
			sy := bounds.Min.Y + y*h/nh
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// maxInt 两整数取大。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
