package reward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	cdprotoLog "github.com/chromedp/cdproto/log"
	cdprotoRuntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// pinnedCDNRe 钉死在公网 CDN 精确版本的库（checks.py:31-33 PINNED_CDN）。
var pinnedCDNRe = regexp.MustCompile(`^https://(?:cdn\.jsdelivr\.net/npm/(?:@[\w.-]+/)?[\w.-]+@\d+\.\d+\.\d+/` +
	`|unpkg\.com/(?:@[\w.-]+/)?[\w.-]+@\d+\.\d+\.\d+/` +
	`|cdnjs\.cloudflare\.com/ajax/libs/[\w.-]+/\d+\.\d+\.\d+/)`)

// browserCandidates 浏览器可执行文件探测顺序（checks.py:71 BROWSER_CHANNELS 的
// Go 等价：chromedp 直驱本机浏览器；CHROME_PATH 优先，供测试注入缺失场景）。
var browserCandidates = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "microsoft-edge"}

// ──────────────────────────── 导出函数 ────────────────────────────

// CDNFile 钉死 CDN 文件的字节：缓存（$REWARD_HOME/cdn，sha256 键）命中直接读，
// 否则下载一次入缓存；取不到返回空（页面侧表现为离线请求失败）
// （checks.py:50-66 cdn_file）。
func CDNFile(target string) []byte {
	folder := filepath.Join(rewardHome(), "cdn")
	cached := filepath.Join(folder, fmt.Sprintf("%x", sha256.Sum256([]byte(target))))
	if data, err := os.ReadFile(cached); err == nil {
		return data
	}
	client := &http.Client{Timeout: CdnSeconds * time.Second}
	response, err := client.Get(target)
	if err != nil {
		return nil // 无网络：与任何离线请求一样失败
	}
	defer func() { _ = response.Body.Close() }()
	body := readAllBytes(response.Body)
	_ = os.MkdirAll(folder, 0o755)
	_ = os.WriteFile(cached, body, 0o644)
	return body
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// browserAvailable 本机是否有可启动的浏览器（checks.py:74-85 launch_browser 的
// 探测面）。CHROME_PATH 显式指定时只认它（测试可注入不存在的路径）。
func browserAvailable() bool {
	if custom := os.Getenv("CHROME_PATH"); custom != "" {
		_, err := exec.LookPath(custom)
		return err == nil || fileExists(custom)
	}
	for _, candidate := range browserCandidates {
		if _, err := exec.LookPath(candidate); err == nil {
			return true
		}
	}
	return false
}

// browserExecPath 启动用的浏览器路径；找不到返回空。
func browserExecPath() string {
	if custom := os.Getenv("CHROME_PATH"); custom != "" && fileExists(custom) {
		return custom
	}
	for _, candidate := range browserCandidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	return ""
}

// runExperiment 对作品跑一次实验，离线语义（checks.py:109-240 run_experiment）。
// 默认页面从本地 origin 服务；"via":"file" 从磁盘以 file:// 打开。返回
// (result, shots, stuck, error)。Go 等价映射（偏差 D-22.10a-1）：chromedp CDP
// 直驱替代 playwright；本地 origin 由 httptest 服务承载（替代 route 拦截），
// 只服务工作区文件与钉死 CDN，其余一律 404——与"离线"同效。
func runExperiment(product string, experiment map[string]any, parentCtx context.Context) (map[string]any, [][2]string, string, error) {
	path, err := filepath.Abs(product)
	if err != nil {
		return nil, nil, "", err
	}
	fromDisk := stringOf(experiment["via"]) == "file"
	pageURL := "file://" + path
	var server *httptest.Server
	if !fromDisk {
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cleaned := strings.Split(r.URL.Path, "#")[0]
			cleaned = strings.Split(cleaned, "?")[0]
			rel, err := url.PathUnescape(strings.TrimPrefix(cleaned, "/"))
			if err != nil {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			target := filepath.Join(filepath.Dir(path), filepath.FromSlash(rel))
			if withinBase(target, filepath.Dir(path)) && fileExists(target) {
				kind := mime.TypeByExtension(filepath.Ext(target))
				if kind == "" {
					kind = "application/octet-stream"
				}
				w.Header().Set("Content-Type", kind)
				_, _ = w.Write(mustRead(target))
				return
			}
			http.Error(w, "not found", http.StatusNotFound) // 空 404：Chrome goto 失败同款
		}))
		server.Start()
		defer server.Close()
		pageURL = server.URL + "/" + url.PathEscape(filepath.Base(path))
	}

	facts := map[string]any{"note": stringOf(experiment["note"]), "opened_as": strings.Split(pageURL, ":")[0] + "://"}
	var shots [][2]string
	pageErrors := []string{}
	snapshots := map[int]bool{}
	if list, ok := experiment["snapshots"].([]any); ok {
		for _, item := range list {
			snapshots[intOf(item)] = true
		}
	}

	// 浏览器上下文（checks.py:141-147）：1280x800 视口、2 倍缩放、headless
	execPath := browserExecPath()
	opts := make([]chromedp.ExecAllocatorOption, 0, len(chromedp.DefaultExecAllocatorOptions)+2)
	opts = append(opts, chromedp.DefaultExecAllocatorOptions[:]...)
	if execPath != "" {
		opts = append(opts, chromedp.ExecPath(execPath))
	}
	opts = append(opts, chromedp.Flag("headless", true))
	allocCtx, allocCancel := chromedp.NewExecAllocator(parentCtx, opts...)
	defer allocCancel()
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()
	browserCtx, browserTimeout := context.WithTimeout(browserCtx, BrowserCheckSeconds*time.Second)
	defer browserTimeout()
	if _, err := chromedp.Run(browserCtx, chromedp.Sleep(1*time.Millisecond)); err != nil {
		return nil, nil, "", fmt.Errorf("no browser could start (chromedp/Chrome): %s", Clip(err.Error(), 300))
	}
	// pageerror 与 console error 收集（checks.py:148-149）
	if err := chromedp.Listen(browserCtx, func(ev any) {
		switch event := ev.(type) {
		case *cdprotoRuntime.EventExceptionThrown:
			if event.ExceptionDetails != nil {
				pageErrors = append(pageErrors, event.ExceptionDetails.Text)
			}
		case *cdprotoLog.EventEntryAdded:
			if event.Entry.Level == "error" {
				pageErrors = append(pageErrors, event.Entry.Text)
			}
		}
	}); err != nil {
		return nil, nil, "", err
	}
	if err := chromedp.Do(browserCtx, chromedp.EmulateViewport(1280, 800, chromedp.EmulateScale(2))); err != nil {
		return nil, nil, "", err
	}

	waited := 0
	stuck := ""
	if !fromDisk {
		// HTTP 状态预检（checks.py:151-152）：页面没加载是检查失败，不是作品缺陷
		response, err := http.Get(pageURL)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode >= 400 {
				return nil, nil, "", fmt.Errorf("the page did not load: HTTP %d for %s", response.StatusCode, pageURL)
			}
		}
	}
	if err := chromedp.Do(browserCtx, chromedp.Navigate(pageURL)); err != nil {
		return nil, nil, "", err
	}
	// 加载后 500ms 与 loaded 截图（checks.py:153-156）
	if err := chromedp.Do(browserCtx, chromedp.Sleep(500*time.Millisecond)); err != nil {
		return nil, nil, "", err
	}
	if data, shotErr := fullScreenshotJPEG(browserCtx, 80); shotErr == nil {
		shots = append(shots, [2]string{"loaded", data})
	}
	factsList := []any{}
	actions, _ := experiment["actions"].([]any)
	for index, raw := range actions {
		action, _ := raw.(map[string]any)
		result := map[string]any{"index": float64(index), "action": action}
		if stringOf(action["type"]) == "wait" {
			ms := intOf(action["ms"])
			if ms > MaxWaitMs-waited {
				ms = MaxWaitMs - waited
			}
			if ms < 0 {
				ms = 0
			}
			action["ms"] = ms
			waited += ms
		}
		kind := stringOf(action["type"])
		if kind == "" {
			result["ok"], result["error"] = false, "ValueError: action needs 'type'"
			factsList = append(factsList, result)
			break
		}
		actionErr := runBrowserActionSafe(browserCtx, kind, action, &shots, index)
		if actionErr != nil && strings.Contains(actionErr.Error(), "probe did not return") {
			stuck = fmt.Sprintf("the probe did not return within %d s: the page is stuck (a loop "+
				"that never ends, or a promise that never settles); the rest of this check "+
				"did not run", ProbeSeconds)
			result["ok"], result["error"] = false, "TimeoutError: "+stuck
			factsList = append(factsList, result)
			break
		}
		if actionErr != nil {
			result["ok"], result["error"] = false, Clip("Error: "+actionErr.Error(), 300)
		} else {
			result["ok"] = true
			if value, ok := action["_probe_value"]; ok {
				result["value"] = value
				delete(action, "_probe_value")
			}
		}
		factsList = append(factsList, result)
		if stuck != "" { // 页面不再应答：后续动作与截图都会挂在它上面
			break
		}
		if snapshots[index] {
			if data, shotErr := fullScreenshotJPEG(browserCtx, 80); shotErr == nil {
				shots = append(shots, [2]string{fmt.Sprintf("after action %d", index), data})
			}
		}
	}
	facts["actions"] = factsList
	if len(pageErrors) > 20 {
		pageErrors = pageErrors[:20]
	}
	facts["page_errors"] = anySliceOf(pageErrors)
	return facts, shots, stuck, nil
}

// runBrowserActionSafe 动作执行包装：actionField 的 panic（缺字段）转证据错误，
// 不炸整次检查（checks.py:102 "reported as evidence, not the run"）。
func runBrowserActionSafe(ctx context.Context, kind string, action map[string]any, shots *[][2]string, index int) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	return runBrowserAction(ctx, kind, action, shots, index)
}

// runBrowserAction 单个动作执行（checks.py:160-236 的分支一比一）。
func runBrowserAction(ctx context.Context, kind string, action map[string]any, shots *[][2]string, index int) error {
	switch kind {
	case "click":
		selector := actionField(action, "selector")
		return withTimeout(ctx, 3*time.Second, chromedp.Click(selector))
	case "click_at":
		selector := actionField(action, "selector")
		box, err := boundingBox(ctx, selector)
		if err != nil {
			return err
		}
		x := box.x + box.width*0.5
		y := box.y + box.height*0.5
		if action["x"] != nil {
			x = box.x + box.width*floatOf(action["x"])
		}
		if action["y"] != nil {
			y = box.y + box.height*floatOf(action["y"])
		}
		return chromedp.Do(ctx, chromedp.MouseClickXY(x, y))
	case "drag", "wheel":
		selector := stringOf(action["selector"])
		if selector == "" {
			selector = "canvas, body"
		}
		box, err := boundingBox(ctx, selector)
		if err != nil {
			return err
		}
		fromX, fromY := 0.5, 0.5
		if pair, ok := action["from"].([]any); ok && len(pair) == 2 {
			fromX, fromY = floatOf(pair[0]), floatOf(pair[1])
		}
		if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved, box.x+box.width*fromX, box.y+box.height*fromY)); err != nil {
			return err
		}
		if kind == "wheel" {
			dy := floatOf(action["dy"])
			if dy == 0 {
				dy = 300
			}
			return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				params := input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseWheel,
					X: box.x + box.width/2, Y: box.y + box.height/2, DeltaY: dy}
				_, err := cdp.Call(ctx, t, input.DispatchMouseEvent, params)
				return err
			}))
		}
		if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MousePressed, box.x+box.width*fromX, box.y+box.height*fromY,
			chromedp.ButtonType(input.MouseButtonLeft), chromedp.ClickCount(1))); err != nil {
			return err
		}
		toX, toY := 0.7, 0.5
		if pair, ok := action["to"].([]any); ok && len(pair) == 2 {
			toX, toY = floatOf(pair[0]), floatOf(pair[1])
		}
		steps := intOf(action["steps"])
		if steps < 2 {
			steps = 2
		}
		if steps > 60 {
			steps = 60
		}
		for i := 1; i <= steps; i++ {
			t := float64(i) / float64(steps)
			if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved,
				box.x+box.width*(fromX+(toX-fromX)*t), box.y+box.height*(fromY+(toY-fromY)*t))); err != nil {
				return err
			}
		}
		if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseReleased, box.x+box.width*toX, box.y+box.height*toY,
			chromedp.ButtonType(input.MouseButtonLeft), chromedp.ClickCount(1))); err != nil {
			return err
		}
		return chromedp.Do(ctx, chromedp.Sleep(300*time.Millisecond))
	case "key":
		key := actionField(action, "key")
		if err := keyEvent(ctx, input.DispatchKeyEventTypeKeyDown, key); err != nil {
			return err
		}
		_ = chromedp.Do(ctx, chromedp.Sleep(time.Duration(intOf(action["hold_ms"]))*time.Millisecond))
		return keyEvent(ctx, input.DispatchKeyEventTypeKeyUp, key)
	case "wait":
		return chromedp.Do(ctx, chromedp.Sleep(time.Duration(intOf(action["ms"]))*time.Millisecond))
	case "probe":
		script := actionField(action, "script")
		probeCtx, cancel := context.WithTimeout(ctx, ProbeSeconds*time.Second)
		defer cancel()
		value, err := chromedp.Run(probeCtx, chromedp.Evaluate[any](script, chromedp.EvalAwaitPromise))
		if err != nil {
			if probeCtx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("the probe did not return within %d s", ProbeSeconds)
			}
			return err
		}
		action["_probe_value"] = value
		return nil
	case "closeup":
		selector := stringOf(action["selector"])
		if selector == "" {
			selector = "body"
		}
		// 元素特写截图（checks.py:208-214 bounding box+clip 的等价：元素整体
		// 特写满足"看清主体"语义，region 子区域随 D-22.10a-1 登记）
		data, err := chromedp.Run(ctx, chromedp.Screenshot(selector, chromedp.NodeVisible))
		if err != nil {
			return err
		}
		jpegData, err := pngToJPEG(data, 90)
		if err != nil {
			return err
		}
		*shots = append(*shots, [2]string{fmt.Sprintf("close-up at action %d", index), jpegData})
		return nil
	case "scroll":
		target := stringOf(action["selector"])
		if target != "" {
			return chromedp.Do(ctx, chromedp.ScrollIntoView(target), chromedp.Sleep(300*time.Millisecond))
		}
		pages := floatOf(action["pages"])
		if pages == 0 {
			pages = 1
		}
		return chromedp.Do(ctx,
			chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				_, err := chromedp.Run(ctx, chromedp.Evaluate[bool](fmt.Sprintf(
					"(() => { window.scrollBy(0, window.innerHeight * %f); return true; })()", pages)))
				return err
			}),
			chromedp.Sleep(300*time.Millisecond))
	case "screenshot", "snapshot":
		data, err := fullScreenshotJPEG(ctx, 80)
		if err != nil {
			return err
		}
		*shots = append(*shots, [2]string{fmt.Sprintf("after action %d", index), data})
		return nil
	}
	return fmt.Errorf("unknown action type %q", kind)
}

// ──────────────────────────── 辅助 ────────────────────────────

// withTimeout 动作限时包装（playwright 各动作 timeout=3000 的等价）。
func withTimeout(ctx context.Context, d time.Duration, action chromedp.Action[chromedp.Void]) error {
	actionCtx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	_, err := chromedp.Run(actionCtx, action)
	return err
}

// boundingBox 元素包围盒（playwright bounding_box 的 JS 等价，D-22.10a-1）。
type boxRect struct{ x, y, width, height float64 }

// boundingBox 查询选择器对应元素的包围盒（宽高与坐标），元素不存在时返回错误。
func boundingBox(ctx context.Context, selector string) (boxRect, error) {
	script := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return null;
		const r = el.getBoundingClientRect();
		return {x: r.x, y: r.y, width: r.width, height: r.height};
	})()`, jsString(selector))
	out, err := chromedp.Run(ctx, chromedp.Evaluate[map[string]any](script))
	if err != nil || out == nil {
		return boxRect{}, fmt.Errorf("selector %q has no bounding box", selector)
	}
	return boxRect{floatOf(out["x"]), floatOf(out["y"]), floatOf(out["width"]), floatOf(out["height"])}, nil
}

// fullScreenshotJPEG 整页截图 jpeg（quality 档位）。
func fullScreenshotJPEG(ctx context.Context, quality int) (string, error) {
	data, err := chromedp.Run(ctx, chromedp.FullScreenshot(quality))
	if err != nil {
		return "", err
	}
	return base64Of(data), nil
}

// pngToJPEG png 字节转 jpeg q90。
func pngToJPEG(data []byte, quality int) (string, error) {
	picture, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	buffer := &bytes.Buffer{}
	if err := jpeg.Encode(buffer, picture, &jpeg.Options{Quality: quality}); err != nil {
		return "", err
	}
	return base64Of(buffer.Bytes()), nil
}

// keyEvent 键盘按下/抬起（kb 包无 hold 形态，直接派发 input.DispatchKeyEvent）。
func keyEvent(ctx context.Context, typ input.DispatchKeyEventType, key string) error {
	params := input.DispatchKeyEventParams{Type: typ, Key: key}
	if len([]rune(key)) == 1 {
		params.Text = key
	}
	_, err := chromedp.Run(ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, input.DispatchKeyEvent, params)
		return err
	}))
	return err
}

// jsString JS 字符串字面量转义。
func jsString(value string) string {
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, "\n", `\n`)
	return `"` + escaped + `"`
}

// isTimeoutErr 是否限时类错误（checks.py:459-460 asyncio.TimeoutError 等价）。
func isTimeoutErr(err error) bool {
	return err != nil && (err == context.DeadlineExceeded ||
		strings.Contains(err.Error(), "context deadline exceeded"))
}

// maxFloat 两浮点取大。
func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// readAllBytes 读全量字节。
func readAllBytes(r interface{ Read([]byte) (int, error) }) []byte {
	data := []byte{}
	buffer := make([]byte, 32*1024)
	for {
		n, err := r.Read(buffer)
		data = append(data, buffer[:n]...)
		if err != nil {
			break
		}
	}
	return data
}

// toAnySlice []string → []any。
func anySliceOf(values []string) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

// fileExists 文件存在判断。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// actionField 动作必填字段（checks.py:101-106 _field）。
func actionField(action map[string]any, name string) string {
	value := stringOf(action[name])
	if value == "" {
		panic(fmt.Sprintf("action %q needs '%s'", stringOf(action["type"]), name))
	}
	return value
}
