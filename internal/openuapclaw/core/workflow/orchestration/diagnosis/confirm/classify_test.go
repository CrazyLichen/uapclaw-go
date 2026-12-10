package confirm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// TestClassify_保留字直判 零 LLM 路径：classifier 传 nil 也必须直判。
func TestClassify_保留字直判(t *testing.T) {
	got, via, _ := ClassifyUserInput(context.Background(), nil, ReservedResolved)
	if got != diagstate.ConfirmAnswered || via != viaReserved {
		t.Fatalf("resolved: got=%s via=%s", got, via)
	}
	got, via, _ = ClassifyUserInput(context.Background(), nil, ReservedUnresolved)
	if got != diagstate.ConfirmUnresolvedSupplement || via != viaReserved {
		t.Fatalf("unresolved: got=%s via=%s", got, via)
	}
}

// TestClassify_LLM三态 httptest 端点真实调用一次（结构化响应）。
func TestClassify_LLM三态(t *testing.T) {
	cases := map[string]diagstate.ConfirmAnswerKind{
		"confirmed":             diagstate.ConfirmAnswered,
		"unresolved_supplement": diagstate.ConfirmUnresolvedSupplement,
		"supplement_only":       diagstate.ConfirmSupplementOnly,
	}
	for intent, want := range cases {
		t.Run(intent, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"intent": intent, "confidence": 0.9, "reason": "测试",
				})
			}))
			defer srv.Close()
			got, via, _ := ClassifyUserInput(context.Background(), &IntentClassifier{endpoint: srv.URL}, "还是不行，报错码 E-401")
			if got != want || via != viaLLM {
				t.Fatalf("got=%s via=%s want=%s", got, via, want)
			}
		})
	}
}

// TestClassify_兜底 端点 500 / 畸形响应 / 低置信 / 未配置 → 默认 unresolved_supplement。
func TestClassify_兜底(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	junk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer junk.Close()
	lowConf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"intent": "confirmed", "confidence": 0.3})
	}))
	defer lowConf.Close()
	unknown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"intent": "whatever", "confidence": 0.99})
	}))
	defer unknown.Close()

	cases := map[string]*IntentClassifier{
		"500":    {endpoint: bad.URL},
		"畸形响应":   {endpoint: junk.URL},
		"低置信":    {endpoint: lowConf.URL},
		"未知枚举":   {endpoint: unknown.URL},
		"分类器未配置": nil,
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, via, _ := ClassifyUserInput(context.Background(), c, "随便一句")
			if got != diagstate.ConfirmUnresolvedSupplement || via != viaFallback {
				t.Fatalf("%s: got=%s via=%s", name, got, via)
			}
		})
	}
}

// TestParseClassify_补充信息抽取 supplement 字段随判定返回（spec 31.7b 决议 1/2）
func TestParseClassify_补充信息抽取(t *testing.T) {
	kind, sup, err := parseClassifyWithSupplement(
		`{"intent":"unresolved_supplement","confidence":0.9,"reason":"r","supplement":"重启后报502"}`)
	if err != nil || kind != diagstate.ConfirmUnresolvedSupplement || sup != "重启后报502" {
		t.Fatalf("kind=%v sup=%q err=%v", kind, sup, err)
	}
	kind, sup, err = parseClassifyWithSupplement(
		`{"intent":"unresolved_supplement","confidence":0.9,"reason":"r","supplement":""}`)
	if err != nil || kind != diagstate.ConfirmUnresolvedSupplement || sup != "" {
		t.Fatalf("kind=%v sup=%q err=%v", kind, sup, err)
	}
	kind, sup, err = parseClassifyWithSupplement(
		`{"intent":"confirmed","confidence":0.95,"reason":"r"}`)
	if err != nil || kind != diagstate.ConfirmAnswered || sup != "" {
		t.Fatalf("kind=%v sup=%q err=%v", kind, sup, err)
	}
}
