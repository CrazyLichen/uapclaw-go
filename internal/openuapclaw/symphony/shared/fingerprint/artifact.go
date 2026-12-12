package fingerprint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// ──────────────────────────── 常量 ────────────────────────────

// FingerprintArtifactFilename 指纹产物文件名（对齐 artifact.py:21）
const FingerprintArtifactFilename = "fingerprint.json"

// ──────────────────────────── 结构体 ────────────────────────────

// FingerprintArtifactStore 规范指纹产物的读取与原子发布。
// 对齐 artifact.py:24 FingerprintArtifactStore。
type FingerprintArtifactStore struct {
	// Root 产物根目录（展开用户符号并解析符号链接后的绝对路径）
	Root string
	// Path fingerprint.json 完整路径
	Path string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewFingerprintArtifactStore 构造（对齐 artifact.py:26 __init__）
func NewFingerprintArtifactStore(artifactRoot string) (*FingerprintArtifactStore, error) {
	expanded := expandUser(artifactRoot)
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// 目录可能尚不存在：Python resolve 对缺失路径宽容，回退绝对路径
		resolved = abs
	}
	return &FingerprintArtifactStore{
		Root: resolved,
		Path: filepath.Join(resolved, FingerprintArtifactFilename),
	}, nil
}

// Exists 产物文件是否存在（对齐 artifact.py:31 exists）
func (s *FingerprintArtifactStore) Exists() bool {
	info, err := os.Stat(s.Path)
	return err == nil && info.Mode().IsRegular()
}

// Read 读取并校验指纹产物（对齐 artifact.py:34 read）。
// 缺失→ARTIFACT_NOT_FOUND；读取失败→READ_CALL_FAILED；schema 主版本不匹配→SCHEMA_INVALID。
func (s *FingerprintArtifactStore) Read() (*models.FingerprintArtifact, error) {
	if !s.Exists() {
		return nil, exception.BuildError(exception.StatusComponentSymphonyArtifactNotFound,
			exception.WithParam("reason", fmt.Sprintf("%s does not exist", FingerprintArtifactFilename)))
	}
	payload, err := ReadJSON(s.Path)
	if err != nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonyArtifactReadCallFailed,
			exception.WithParam("reason", errorTypeName(err)))
	}
	if err := validateArtifactSchemaVersion(payload["schema_version"]); err != nil {
		return nil, err
	}
	data, _ := jsonMarshal(payload)
	artifact := &models.FingerprintArtifact{}
	if err := unmarshalArtifact(data, artifact); err != nil {
		return nil, exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "fingerprint artifact does not match its declared schema"))
	}
	return artifact, nil
}

// Publish 校验并原子发布指纹产物（对齐 artifact.py:56 publish）。
func (s *FingerprintArtifactStore) Publish(artifact *models.FingerprintArtifact) error {
	if artifact == nil {
		return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "fingerprint artifact is invalid before publication"))
	}
	// 对齐 model_validate：复用 UnmarshalJSON 校验链
	data, err := jsonMarshal(artifact)
	if err != nil {
		return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "fingerprint artifact is invalid before publication"))
	}
	validated := &models.FingerprintArtifact{}
	if err := unmarshalArtifact(data, validated); err != nil {
		return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "fingerprint artifact is invalid before publication"))
	}
	if err := validateArtifactSchemaVersion(validated.SchemaVersion); err != nil {
		return err
	}
	payload, err := jsonToMap(validated)
	if err != nil {
		return exception.BuildError(exception.StatusComponentSymphonyArtifactWriteCallFailed,
			exception.WithParam("reason", errorTypeName(err)))
	}
	if err := AtomicWriteJSON(s.Path, payload); err != nil {
		return exception.BuildError(exception.StatusComponentSymphonyArtifactWriteCallFailed,
			exception.WithParam("reason", errorTypeName(err)))
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// validateArtifactSchemaVersion schema 版本校验（对齐 artifact.py:79 _validate_schema_version）
func validateArtifactSchemaVersion(value any) error {
	str, ok := value.(string)
	if !ok || strings.TrimSpace(str) == "" {
		return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", "schema_version is required"))
	}
	supportedMajor := strings.Split(FingerprintSchemaVersion, ".")[0]
	artifactMajor := strings.Split(str, ".")[0]
	if artifactMajor != supportedMajor {
		return exception.BuildError(exception.StatusComponentSymphonySchemaInvalid,
			exception.WithParam("reason", fmt.Sprintf("unsupported fingerprint schema major version: %s", artifactMajor)))
	}
	return nil
}

// expandUser 展开 ~ 前缀（对齐 Path.expanduser）
func expandUser(path string) string {
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err == nil {
			if path == "~" {
				return home
			}
			if strings.HasPrefix(path, "~/") {
				return filepath.Join(home, path[2:])
			}
		}
	}
	return path
}

// errorTypeName 错误类型名（对齐 type(exc).__name__）
func errorTypeName(err error) string {
	return fmt.Sprintf("%T", err)
}

// jsonMarshal JSON 序列化助手
func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

// unmarshalArtifact 反序列化为 FingerprintArtifact（走自定义 UnmarshalJSON 校验链）
func unmarshalArtifact(data []byte, target *models.FingerprintArtifact) error {
	return json.Unmarshal(data, target)
}

// jsonToMap 转换为 JSON map（model_dump(mode="json") 等价）
func jsonToMap(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}
