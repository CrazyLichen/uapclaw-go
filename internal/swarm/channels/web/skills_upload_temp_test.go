package web

// skills_upload_temp 单测：/file-api/skills/upload-temp 处理链。
// 对齐 Python: test_app_web_skill_upload.py 的核心断言。

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

// buildMultipartFileBody 构造含单个 file 字段的 multipart 请求体。
func buildMultipartFileBody(t *testing.T, filename string, content []byte) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	boundary := "testboundary1234567890"
	buf.WriteString("Content-Type: multipart/form-data; boundary=" + boundary + "\r\n\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"file\"; filename=\"" + filename + "\"\r\n")
	buf.WriteString("Content-Type: application/zip\r\n\r\n")
	buf.Write(content)
	buf.WriteString("\r\n--" + boundary + "--\r\n")
	return "multipart/form-data; boundary=" + boundary, buf.Bytes()
}

func TestSkillsUploadTempHTTP_上传zip成功返回路径(t *testing.T) {
	ct, body := buildMultipartFileBody(t, "demo.zip", []byte("fake-zip-bytes"))
	status, payload := skillsUploadTempHTTP(ct, body)
	if status != 200 {
		t.Fatalf("status=%d payload=%v", status, payload)
	}
	path, _ := payload["path"].(string)
	if path == "" || !strings.HasSuffix(path, "demo.zip") {
		t.Fatalf("path=%q", path)
	}
}

func TestSkillsUploadTempHTTP_缺少file字段(t *testing.T) {
	var buf bytes.Buffer
	boundary := "b1234567890"
	buf.WriteString("Content-Type: multipart/form-data; boundary=" + boundary + "\r\n\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"other\"\r\n\r\n")
	buf.WriteString("x\r\n--" + boundary + "--\r\n")
	status, payload := skillsUploadTempHTTP(buf.String(), buf.Bytes())
	if status != 400 || payload["code"] != skillErrInvalidPackage {
		t.Fatalf("status=%d payload=%v", status, payload)
	}
}

func TestSkillsUploadTempHTTP_非multipart拒绝(t *testing.T) {
	status, payload := skillsUploadTempHTTP("application/json", []byte("{}"))
	if status != 400 || payload["code"] != skillErrInvalidPackage {
		t.Fatalf("status=%d payload=%v", status, payload)
	}
}

func TestSkillsUploadTempHTTP_非法文件名(t *testing.T) {
	// 注：Go mime/multipart 解析器已将 "../evil.zip" 清洗为 "evil.zip"，
	// 守卫保留作为纵深防御；此处断言解析器未清洗的保留名/分隔符场景。
		for _, name := range []string{"a\\b.zip", "CON.zip", "x:y.zip"} {
		ct, body := buildMultipartFileBody(t, name, []byte("z"))
		status, payload := skillsUploadTempHTTP(ct, body)
		if status != 400 || payload["code"] != skillErrUnsafePath {
			t.Fatalf("name=%q status=%d payload=%v", name, status, payload)
		}
	}
}

func TestWindowsReservedName(t *testing.T) {
	cases := map[string]bool{
		"CON.zip": true, "con.txt": true, "com1.rar": true, "lpt9.doc": true,
		"normal.zip": false, "conan.zip": false, "CON": true,
	}
	for name, want := range cases {
		if got := windowsReservedName(name); got != want {
			t.Fatalf("name=%q got=%v want=%v", name, got, want)
		}
	}
}

func TestHandleSkillsUploadTemp_Handler(t *testing.T) {
	ct, body := buildMultipartFileBody(t, "demo.zip", []byte("z"))
	req := httptest.NewRequest("POST", "/file-api/skills/upload-temp", bytes.NewReader(body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	HandleSkillsUploadTemp(rec, req)
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(`"path"`)) {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
}
