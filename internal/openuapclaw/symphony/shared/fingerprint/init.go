// init.go 包导出面索引（对齐 fingerprint/__init__.py 94 行的 __all__）。
// Go 无运行时 re-export：本文件以编译期断言锁定导出符号存在性，
// 未实现的（Task7/8 批次）以占位断言注释登记，实现后补齐。
package fingerprint

import (
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 导出函数 ────────────────────────────

// 已导出符号编译期断言（Task6 批次）
var (
	// settings.py 面
	_ = FingerprintSchemaVersion
	_ = ExtractionProtocolVersion
	_ = EvaluationProtocolVersion
	_ = DefaultFingerprintSettings
	// io.py 面
	_ = AtomicWriteJSON
	_ = ReadJSON
	// artifact.py 面
	_ = FingerprintArtifactFilename
	_ = NewFingerprintArtifactStore
	// safe_filesystem.py 面
	_ = OpenRegularFileNoFollow
	// graph_compat.py 面
	_ = FingerprintFromDict
	_ = CoerceFingerprint
	// resources 面
	_ = DataTypesYAML
	// models 再导出面（Python __init__ 从 models 导入 CapabilityFingerprint）
	_ = models.NewCapabilityFingerprint
)

// Task7/8 批次待落符号（Python __init__ 导出面，落齐后补断言）：
// fingerprint/normalization.py：DataTypeResolution/DataTypeVocabulary/IONameResolution/IONameTerm/
//   IONameVocabulary/IONormalizationResult/NormalizationDecision/NormalizationIssue/
//   build_io_name_vocabulary/normalize_capability_type/normalize_io_name/normalize_io_specs/
//   normalize_io_specs_with_audit/normalize_io_specs_with_issues
// fingerprint/parser.py：ManifestDiagnostic/ParsedSkillManifest/SkillManifestParser
// fingerprint/scanner.py：ScanDiagnostic/ScanResult/SkillFolderScanner/build_source_snapshot
// fingerprint/extractor.py：CapabilityFingerprintExtractor/ExtractionOutcome/capability_content_hash
// fingerprint/service.py：FingerprintService
// fingerprint/cache.go：FingerprintCache/FingerprintCacheSnapshot
