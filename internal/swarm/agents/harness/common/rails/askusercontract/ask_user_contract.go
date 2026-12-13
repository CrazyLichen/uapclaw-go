package askusercontract

// ──────────────────────────── 常量 ────────────────────────────

// MaxStructuredQuestions 单次结构化反问允许的最大问题数。
// root_ask_user 的 questions 数量校验、root_context 的意图轮次校验都用这个上限。
// Python: MAX_STRUCTURED_QUESTIONS = 4
const MaxStructuredQuestions = 4
