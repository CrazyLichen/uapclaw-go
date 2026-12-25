package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// newTrajectoryRouter 装配轨迹八条 GET 读路由的测试路由器。
func newTrajectoryRouter() chi.Router {
	router := chi.NewRouter()
	RegisterTrajectoryHTTPRoutes(router, newTestChannel())
	return router
}

// TestTrajectoryRoutes_八条GET契约 逐路由 GET 可达（上游失败形态不在此断言，
// 由 dispatch 面测试覆盖）；POST 命中 405 METHOD_NOT_ALLOWED。
// Python 对照: test_trajectory_http.py test_attach_trajectory_routes_
// registers_all_paths + test_archive_route_is_export_only_。
func TestTrajectoryRoutes_八条GET契约(t *testing.T) {
	router := newTrajectoryRouter()
	paths := []string{
		"/api/trajectory/sessions/session-1/subjects",
		"/api/trajectory/sessions/session-1/stream-frames",
		"/api/trajectory/sessions/session-1/sequences",
		"/api/trajectory/sessions/session-1/archive",
		"/api/trajectory/sessions/session-1/checkpoints",
		"/api/trajectory/sessions/session-1/usage",
		"/api/trajectory/sessions/session-1/subjects/main/records",
		"/api/trajectory/sessions/session-1/traces/abc/spans/01/raw",
	}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		// 上游未装配时 GET 允许 4xx/5xx 业务形态，但绝不接受 404 路由未挂载
		// 之外的 405（method 白名单必须放行 GET）。
		if rec.Code == http.StatusMethodNotAllowed {
			t.Errorf("GET %s 不应 405（路由 method 白名单漏放行）", path)
		}
	}

	// POST 命中 405：export-only（Python POST archive → 405 METHOD_NOT_ALLOWED）
	req := httptest.NewRequest(http.MethodPost, "/api/trajectory/sessions/session-1/archive", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST archive 应 405，得 %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("405 应带 no-store，得 %q", got)
	}

	// 未知路径 → 404 NOT_FOUND（error boundary 兜底形态）
	req = httptest.NewRequest(http.MethodGet, "/api/trajectory/unknown", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("未知路径应 404，得 %d", rec.Code)
	}

	// DELETE 亦 405
	req = httptest.NewRequest(http.MethodDelete, "/api/trajectory/sessions/session-1/subjects", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE 应 405，得 %d", rec.Code)
	}
}

// TestTrajectoryErrorBoundary_panic兜底 boundary 捕获 handler panic →
// 500 TRAJECTORY_REQUEST_FAILED（Python error boundary :608-618）。
func TestTrajectoryErrorBoundary_panic兜底(t *testing.T) {
	router := chi.NewRouter()
	router.Use(trajectoryErrorBoundary)
	router.Get("/panic", func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom")
	})
	req := httptest.NewRequest(http.MethodGet, "/panic", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("panic 应兜底 500，得 %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("兜底 500 应带 no-store，得 %q", got)
	}
	if want := "TRAJECTORY_REQUEST_FAILED"; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("兜底体应含 %s，得 %s", want, rec.Body.String())
	}
}

// TestTrajectoryMethodNotAllowed兜底 405 兜底响应形态（:304）。
func TestTrajectoryMethodNotAllowed兜底(t *testing.T) {
	rec := httptest.NewRecorder()
	trajectoryMethodNotAllowed(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("应 405，得 %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("应带 no-store，得 %q", got)
	}
	if !strings.Contains(rec.Body.String(), "METHOD_NOT_ALLOWED") {
		t.Errorf("体应含 METHOD_NOT_ALLOWED，得 %s", rec.Body.String())
	}
}
