package skill

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ErrCodeInvalidPackage 无效包体
	ErrCodeInvalidPackage = "SKILL_INVALID_PACKAGE"
	// ErrCodeInvalidMetadata 元数据无效
	ErrCodeInvalidMetadata = "SKILL_INVALID_METADATA"
	// ErrCodeReservedPath 保留路径
	ErrCodeReservedPath = "SKILL_RESERVED_PATH"
	// ErrCodeImportOverwriteRequired 需要覆盖确认
	ErrCodeImportOverwriteRequired = "SKILL_IMPORT_OVERWRITE_REQUIRED"
	// ErrCodeAlreadyExists 同名已存在
	ErrCodeAlreadyExists = "SKILL_ALREADY_EXISTS"
	// ErrCodeNameConflict 名称冲突
	ErrCodeNameConflict = "SKILL_NAME_CONFLICT"
	// ErrCodeNotFound 技能不存在
	ErrCodeNotFound = "SKILL_NOT_FOUND"
	// ErrCodeOperationUnsupported 操作不支持
	ErrCodeOperationUnsupported = "SKILL_OPERATION_UNSUPPORTED"
	// ErrCodeUnsafePath 不安全路径
	ErrCodeUnsafePath = "SKILL_UNSAFE_PATH"
	// ErrCodeVersionNotFound 版本不存在
	ErrCodeVersionNotFound = "SKILL_VERSION_NOT_FOUND"
	// ErrCodeVersionInvalid 版本内容无效
	ErrCodeVersionInvalid = "SKILL_VERSION_CONTENT_INVALID"
)

// ──────────────────────────── 结构体 ────────────────────────────

// RPCError 技能 RPC 业务错误（携带稳定错误码）
type RPCError struct {
	// Code 错误码
	Code string
	// Message 错误信息
	Message string
}

// Error 实现 error 接口
func (e *RPCError) Error() string { return e.Message }

// ErrorCode 返回稳定错误码
func (e *RPCError) ErrorCode() string { return e.Code }

// NewRPCError 构造技能 RPC 错误
func NewRPCError(code string, message string) *RPCError {
	return &RPCError{Code: code, Message: message}
}

// skillRPCError 按错误码与消息构造技能 RPC 错误。
func skillRPCError(code string, message string) error {
	return NewRPCError(code, message)
}
