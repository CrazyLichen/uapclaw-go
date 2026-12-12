package exception

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// Symphony 组件 119000–119099（对齐 core/common/exception/codes.py:173-183）

	// StatusComponentSymphonyInventoryInvalid Symphony 能力清单非法
	StatusComponentSymphonyInventoryInvalid = NewStatusCode(
		"COMPONENT_SYMPHONY_INVENTORY_INVALID", 119000,
		"component symphony inventory is invalid, reason: {reason}")
	// StatusComponentSymphonyConfigError Symphony 配置错误
	StatusComponentSymphonyConfigError = NewStatusCode(
		"COMPONENT_SYMPHONY_CONFIG_ERROR", 119001,
		"component symphony config error, reason: {reason}")
	// StatusComponentSymphonySchemaInvalid Symphony 契约 schema 非法
	StatusComponentSymphonySchemaInvalid = NewStatusCode(
		"COMPONENT_SYMPHONY_SCHEMA_INVALID", 119002,
		"component symphony schema is invalid, reason: {reason}")
	// StatusComponentSymphonyArtifactNotFound Symphony 产物不存在
	StatusComponentSymphonyArtifactNotFound = NewStatusCode(
		"COMPONENT_SYMPHONY_ARTIFACT_NOT_FOUND", 119003,
		"component symphony artifact not found, reason: {reason}")
	// StatusComponentSymphonyArtifactReadCallFailed Symphony 产物读取失败
	StatusComponentSymphonyArtifactReadCallFailed = NewStatusCode(
		"COMPONENT_SYMPHONY_ARTIFACT_READ_CALL_FAILED", 119004,
		"component symphony artifact read call failed, reason: {reason}")
	// StatusComponentSymphonyArtifactWriteCallFailed Symphony 产物写入失败
	StatusComponentSymphonyArtifactWriteCallFailed = NewStatusCode(
		"COMPONENT_SYMPHONY_ARTIFACT_WRITE_CALL_FAILED", 119005,
		"component symphony artifact write call failed, reason: {reason}")
	// StatusComponentSymphonyLLMCallFailed Symphony LLM 调用失败
	StatusComponentSymphonyLLMCallFailed = NewStatusCode(
		"COMPONENT_SYMPHONY_LLM_CALL_FAILED", 119006,
		"component symphony llm call failed, reason: {reason}")
	// StatusComponentSymphonyBuildStateInvalid 指纹构建状态非法
	StatusComponentSymphonyBuildStateInvalid = NewStatusCode(
		"COMPONENT_SYMPHONY_BUILD_STATE_INVALID", 119010,
		"component symphony build state is invalid, reason: {reason}")
	// StatusComponentSymphonyBuildRuntimeError 指纹构建运行时错误
	StatusComponentSymphonyBuildRuntimeError = NewStatusCode(
		"COMPONENT_SYMPHONY_BUILD_RUNTIME_ERROR", 119011,
		"component symphony build runtime error, reason: {reason}")
	// StatusComponentSymphonyBuildInterrupted 指纹构建被取消
	StatusComponentSymphonyBuildInterrupted = NewStatusCode(
		"COMPONENT_SYMPHONY_BUILD_INTERRUPTED", 119012,
		"component symphony build interrupted, reason: {reason}")
)
