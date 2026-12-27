package observation

// evaluation_cases.go Go-only 评估轨迹 JSONL 存储（D-16.10-8）。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// EvaluationCaseStore 评估轨迹用例存储（<graph_dir>/evolution/evaluation_cases.jsonl）。
type EvaluationCaseStore struct {
	root     string
	path     string
	lockPath string
}

// NewEvaluationCaseStore 构造评估轨迹存储。
func NewEvaluationCaseStore(graphArtifactRoot string) *EvaluationCaseStore {
	root := filepath.Join(graphArtifactRoot, "evolution")
	return &EvaluationCaseStore{
		root:     root,
		path:     filepath.Join(root, "evaluation_cases.jsonl"),
		lockPath: filepath.Join(root, ".evaluation_cases.lock"),
	}
}

// Append 追加评估用例（加锁、逐行 JSON、去重由 Load 完成）。
func (s *EvaluationCaseStore) Append(cases []models.EvaluationCase) error {
	if len(cases) == 0 {
		return nil
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	release, err := acquireFileLock(s.lockPath, defaultLockTimeout)
	if err != nil {
		return err
	}
	defer release()
	file, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for i := range cases {
		encoded, encodeErr := utils.MarshalNoEscape(cases[i])
		if encodeErr != nil {
			return encodeErr
		}
		if _, writeErr := file.Write(append(encoded, '\n')); writeErr != nil {
			return writeErr
		}
	}
	return file.Sync()
}

// Load 读取全部合法评估用例（文件缺失返回 nil,nil；坏行 Warn 跳过；按 case_id 去重保留首条）。
func (s *EvaluationCaseStore) Load() ([]models.EvaluationCase, error) {
	file, err := os.Open(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	cases := []models.EvaluationCase{}
	seen := map[string]bool{}
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item models.EvaluationCase
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			logger.Warn(logger.ComponentAgentCore).
				Int("line", lineNumber).
				Str("error_type", fmt.Sprintf("%T", err)).
				Msg("Symphony evaluation case line skipped")
			continue
		}
		if item.CaseID == "" || seen[item.CaseID] {
			continue
		}
		seen[item.CaseID] = true
		cases = append(cases, item)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return cases, nil
}
