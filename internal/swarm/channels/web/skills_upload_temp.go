// 技能 multipart 上传处理（/file-api/skills/upload-temp）。
// 对应 Python: jiuwenswarm/server/runtime/skill/skills_multipart_http.py
// handle_skills_upload_temp_http（浏览器上传 zip 落临时目录，返回后续
// skills.import_upload WS RPC 使用的本地路径）。
//
// 范围说明：Python 同文件还有 /file-api/skills/import、
// /file-api/skills/create-from-knowledge 的 HTTP 直传端点，Go 前端走
// skills.import_upload / skills.create_from_knowledge WS 方法，不在本文件移植范围。
package web

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// skillUploadField 单个 multipart 字段：带 filename 的为文件，否则为普通文本值。
type skillUploadField struct {
	Filename string
	Content  []byte
	Text     string
	IsFile   bool
}

// skillRPCError 技能上传 HTTP 稳定业务错误（带 code，对齐 Python SkillRpcError）。
type skillRPCError struct {
	Code    string
	Message string
}

// Error 返回技能 RPC 错误的错误消息（实现 error 接口）。
func (e *skillRPCError) Error() string { return e.Message }

// ──────────────────────────── 常量 ────────────────────────────
const (
	// skillErrInvalidPackage 无效包体（对齐 Python ERROR_SKILL_INVALID_PACKAGE）。
	skillErrInvalidPackage = "SKILL_INVALID_PACKAGE"
	// skillErrUnsafePath 文件名非法/保留名（对齐 Python ERROR_SKILL_UNSAFE_PATH）。
	skillErrUnsafePath = "SKILL_UNSAFE_PATH"
)

// ──────────────────────────── 导出函数 ────────────────────────────
// HandleSkillsUploadTemp 处理 POST /file-api/skills/upload-temp。
// 对齐 Python: app_web.py:2196-2210 _handle_skills_upload_temp（读请求体 →
// handle_skills_upload_temp_http → 写 JSON）。文件须保留到后续 RPC，
// 包括同名技能覆盖确认后的再次导入。
func HandleSkillsUploadTemp(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"code": skillErrInvalidPackage, "message": "invalid_content_length",
			"error": "invalid_content_length",
		})
		return
	}
	status, payload := skillsUploadTempHTTP(r.Header.Get("Content-Type"), body)
	writeJSON(w, status, payload)
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// skillsUploadTempHTTP 保存上传文件，返回后续 skills.* WebSocket RPC 使用的本地路径。
// 对齐 Python: skills_multipart_http.py:98-132 handle_skills_upload_temp_http。
func skillsUploadTempHTTP(contentType string, body []byte) (int, map[string]any) {
	fields, err := parseMultipartSkillForm(contentType, body)
	if err != nil {
		if rpcErr, ok := err.(*skillRPCError); ok {
			return skillHTTPErrorStatus(rpcErr.Code), skillHTTPErrorBody(rpcErr.Code, rpcErr.Message)
		}
		logger.Error(logComponent).Err(err).Msg("parse skill upload multipart failed")
		return http.StatusInternalServerError, skillHTTPErrorBody(skillErrInvalidPackage, err.Error())
	}
	fileField, ok := fields["file"].(skillUploadField)
	if !ok || !fileField.IsFile {
		return skillHTTPErrorStatus(skillErrInvalidPackage),
			skillHTTPErrorBody(skillErrInvalidPackage, "缺少 file 字段")
	}
	filename := fileField.Filename
	unsafeFilename := filename == "" || filename == "." || filename == ".."
	for _, r := range filename {
		if r == '/' || r == '\\' || r == ':' || r == 0 {
			unsafeFilename = true
			break
		}
	}
	if unsafeFilename || windowsReservedName(filename) {
		return skillHTTPErrorStatus(skillErrUnsafePath),
			skillHTTPErrorBody(skillErrUnsafePath, "文件路径非法或指向保留目录")
	}
	uploadDir, err := os.MkdirTemp("", "jiuwenswarm_skill_upload_")
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("create skill upload temp dir failed")
		return http.StatusInternalServerError, skillHTTPErrorBody(skillErrInvalidPackage, err.Error())
	}
	dest := filepath.Join(uploadDir, filename)
	if err := os.WriteFile(dest, fileField.Content, 0o644); err != nil {
		_ = os.RemoveAll(uploadDir)
		logger.Error(logComponent).Err(err).Str("path", dest).Msg("write skill upload file failed")
		return http.StatusInternalServerError, skillHTTPErrorBody(skillErrInvalidPackage, err.Error())
	}
	// 文件须保留到后续 RPC，包括同名技能覆盖确认后的再次导入。
	return http.StatusOK, map[string]any{"path": dest}
}

// parseMultipartSkillForm // 解析 multipart/form-data，返回字段名 → skillUploadField。
// 对齐 Python: skills_multipart_http.py:65-95 parse_multipart_form。
func parseMultipartSkillForm(contentType string, body []byte) (map[string]any, error) {
	if !strings.Contains(strings.ToLower(contentType), "multipart/form-data") {
		return nil, &skillRPCError{Code: skillErrInvalidPackage, Message: "Content-Type 须为 multipart/form-data"}
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return nil, &skillRPCError{Code: skillErrInvalidPackage, Message: "无法解析 multipart 表单"}
	}
	reader := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
	form, err := reader.ReadForm(int64(len(body)) + 1<<20)
	if err != nil {
		return nil, &skillRPCError{Code: skillErrInvalidPackage, Message: "无法解析 multipart 表单"}
	}
	fields := make(map[string]any)
	for name, values := range form.Value {
		if len(values) > 0 {
			fields[name] = skillUploadField{Text: values[0]}
		}
	}
	for name, headers := range form.File {
		if len(headers) == 0 {
			continue
		}
		fh := headers[0]
		f, openErr := fh.Open()
		if openErr != nil {
			return nil, &skillRPCError{Code: skillErrInvalidPackage, Message: "无法解析 multipart 表单"}
		}
		content, readErr := io.ReadAll(f)
		_ = f.Close()
		if readErr != nil {
			return nil, &skillRPCError{Code: skillErrInvalidPackage, Message: "无法解析 multipart 表单"}
		}
		fields[name] = skillUploadField{Filename: fh.Filename, Content: content, IsFile: true}
	}
	return fields, nil
}

// skillHTTPErrorStatus HTTP 状态映射（对齐 Python _SKILL_HTTP_ERROR_STATUS，
// 仅取本文件会产生的码；缺省 400）。
func skillHTTPErrorStatus(code string) int {
	switch code {
	case "SKILL_ALREADY_EXISTS", "SKILL_IMPORT_OVERWRITE_REQUIRED",
		"SKILL_NAME_CONFLICT", "SKILL_BUILTIN_READ_ONLY":
		return http.StatusConflict
	case "SKILL_NOT_FOUND", "SKILL_VERSION_NOT_FOUND":
		return http.StatusNotFound
	case "SKILL_DOWNLOAD_TOKEN_INVALID":
		return http.StatusUnauthorized
	default:
		return http.StatusBadRequest
	}
}

// windowsReservedName 对齐 Python PureWindowsPath(filename).is_reserved()：
// 主名（首个点之前）大写命中 Windows 保留设备名即保留。
func windowsReservedName(filename string) bool {
	stem := filename
	if idx := strings.IndexByte(stem, '.'); idx >= 0 {
		stem = stem[:idx]
	}
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// skillHTTPErrorBody 对齐 Python skill_http_error_body：{"code","message","error"}。
func skillHTTPErrorBody(code, message string) map[string]any {
	return map[string]any{"code": code, "message": message, "error": message}
}
