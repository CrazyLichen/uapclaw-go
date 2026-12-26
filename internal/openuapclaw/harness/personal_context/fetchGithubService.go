// GitHubFetchService 服务半边：GitHub 仓库抓取与可选代码快照物化。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/github.py:980-1303
// （一比一移植；基建 helpers 见 fetchGithub.go）。
package personal_context

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// GitHubFetchService 抓取一个 GitHub 仓库并按需物化选中的代码快照。
// Python: github.py:980-982 GitHubFetchService（config/home 存储对齐基类 __init__）
type GitHubFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGithubFetchService 缝1 工厂注册体。
// Python: github.py:980 GitHubFetchService(config, home=...)
func NewGithubFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &GitHubFetchService{config: config, home: home}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: github.py:983-1184 prepare_run（步骤顺序/分支/提前返回一比一）
func (s *GitHubFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID // Python: del run_id
	root, err := githubServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return nil, err
	}
	if err := githubDiscardCandidate(root); err != nil {
		return nil, err
	}
	if err := githubValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(s.config.Credentials["token"])
	if token == "" {
		return nil, githubFetchError("GitHub token is required", nil)
	}
	source := s.config.Source
	owner := strings.TrimSpace(sourceString(source, "owner"))
	repo := strings.TrimSpace(sourceString(source, "repo"))
	resources := sourceStringList(source, "resources")
	maxItems := githubDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	metadataRequests := 0

	// request_json 闭包：元数据请求预算计数（Python: github.py:1010-1021）
	requestJSON := func(requestURL string, requestToken string, params map[string]any, allowNotFound bool) (any, error) {
		if metadataRequests >= githubMaxMetadataRequests {
			return nil, githubFetchError("GitHub metadata request budget exceeded", nil)
		}
		metadataRequests++
		return githubRequestJSON(ctx, requestURL, requestToken, params, allowNotFound)
	}

	metadataPayload, err := requestJSON(fmt.Sprintf("%s/repos/%s/%s", githubAPIRoot, owner, repo), token, nil, false)
	if err != nil {
		return nil, err
	}
	metadata, err := githubAsObject(metadataPayload, "repository metadata")
	if err != nil {
		return nil, err
	}
	defaultBranch, ok := metadata["default_branch"].(string)
	if !ok || strings.TrimSpace(defaultBranch) == "" {
		return nil, githubFetchError("GitHub repository has no default branch", nil)
	}
	defaultBranch = strings.TrimSpace(defaultBranch)
	headSHA, headSHAValid := githubHeadSHA(metadata)
	headTime, headTimeValid := githubHeadTime(metadata)
	needsExactHead := false
	for _, resource := range []string{"readme", "code", "commits"} {
		if containsString(resources, resource) {
			needsExactHead = true
			break
		}
	}
	if needsExactHead {
		branchPayload, err := requestJSON(
			fmt.Sprintf("%s/repos/%s/%s/branches/%s", githubAPIRoot, owner, repo, url.PathEscape(defaultBranch)),
			token, nil, false)
		if err != nil {
			return nil, err
		}
		branch, err := githubAsObject(branchPayload, "default branch")
		if err != nil {
			return nil, err
		}
		branchSHA, branchSHAValid := githubHeadSHA(branch)
		branchTime, branchTimeValid := githubHeadTime(branch)
		headSHA = branchSHA
		headSHAValid = branchSHAValid
		headTime = branchTime
		headTimeValid = branchTimeValid
	}
	if needsExactHead && !headSHAValid {
		return nil, githubFetchError("GitHub default branch has no valid head SHA", nil)
	}
	codeHeadSHA := ""
	codeHeadSHAValid := false
	if containsString(resources, "code") {
		if !headSHAValid {
			return nil, githubFetchError("GitHub default branch has no valid head SHA", nil)
		}
		codeHeadSHA = headSHA
		codeHeadSHAValid = true
	}

	candidates := make([]map[string]any, 0)
	if containsString(resources, "readme") {
		readmePayload, err := requestJSON(
			fmt.Sprintf("%s/repos/%s/%s/readme", githubAPIRoot, owner, repo),
			token, map[string]any{"ref": headSHA}, true)
		if err != nil {
			return nil, err
		}
		if readmePayload != nil {
			readmeObj, err := githubAsObject(readmePayload, "README")
			if err != nil {
				return nil, err
			}
			readmeText, err := githubReadmeText(readmeObj, owner, repo)
			if err != nil {
				return nil, err
			}
			rawSnapshot := githubJSONBytes(readmeObj)
			truncated := len(readmeText) > githubMaxContentChars
			bounded := readmeText
			if truncated {
				bounded = readmeText[:githubMaxContentChars]
			}
			title := fmt.Sprintf("%s/%s README", owner, repo)
			item := &RawChangeItem{
				LogicalID:   fmt.Sprintf("github:%s/%s:repository:readme", owner, repo),
				RevisionID:  githubSHA256(readmeText),
				Operation:   "upsert",
				Title:       &title,
				Content:     &bounded,
				OriginalRef: fmt.Sprintf("https://github.com/%s/%s#readme", owner, repo),
				Metadata: map[string]any{
					"resource":             "readme",
					"repository":           fmt.Sprintf("github:%s/%s", owner, repo),
					"default_branch":       defaultBranch,
					"content_truncated":    truncated,
					"raw_snapshot_omitted": rawSnapshot == nil,
				},
				RawSnapshot: rawSnapshot,
			}
			candidate, err := githubCandidate(item, "readme", headTime, s.config.TimeRange, runStartedAt, nil)
			if err != nil {
				return nil, err
			}
			if candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
	}

	// 三资源发现循环（Python: github.py:1140-1176）
	for _, lane := range []struct {
		resource string
		endpoint string
		label    string
		isCommit bool
	}{{"issues", "issues", "issue", false}, {"pull_requests", "pulls", "pull_request", false}, {"commits", "commits", "commit", true}} {
		if !containsString(resources, lane.resource) {
			continue
		}
		if lane.isCommit {
			if !headSHAValid || !headTimeValid {
				return nil, githubFetchError("GitHub default branch has no usable head metadata", nil)
			}
			headTimeParsed, err := githubParseCandidateTime(headTime, "HEAD")
			if err != nil {
				return nil, err
			}
			discovered, err := githubDiscoverCommits(ctx, requestJSON, owner, repo, token,
				headSHA, headTimeParsed, s.config.TimeRange, runStartedAt, cursor, maxItems, includeFailed)
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, discovered...)
			continue
		}
		discovered, err := githubDiscoverResourceList(ctx, requestJSON, owner, repo, token,
			lane.resource, lane.endpoint, lane.label, s.config.TimeRange, runStartedAt, cursor, maxItems, includeFailed)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, discovered...)
	}

	// code 快照候选（Python: github.py:1178-1200）
	if codeHeadSHAValid {
		candidatePath, err := githubCandidatePath(s.home, s.config.ServiceID)
		if err != nil {
			return nil, err
		}
		codePath := githubResolve(candidatePath)
		title := fmt.Sprintf("%s/%s code", owner, repo)
		content := fmt.Sprintf("GitHub repository code snapshot at commit %s.", codeHeadSHA)
		item := &RawChangeItem{
			LogicalID:   fmt.Sprintf("github:%s/%s:repository:code", owner, repo),
			RevisionID:  codeHeadSHA,
			Operation:   "upsert",
			Title:       &title,
			Content:     &content,
			OriginalRef: fmt.Sprintf("https://github.com/%s/%s/tree/%s", owner, repo, codeHeadSHA),
			Metadata: map[string]any{
				"resource":                 "code",
				"repository":               fmt.Sprintf("github:%s/%s", owner, repo),
				"default_branch":           defaultBranch,
				"head_sha":                 codeHeadSHA,
				"materialized_source_path": codePath,
			},
		}
		extra := map[string]any{
			"owner": owner, "repo": repo, "head_sha": codeHeadSHA,
			"materialized_source_path": codePath,
		}
		candidate, err := githubCandidate(item, "code", headTime, s.config.TimeRange, runStartedAt, extra)
		if err != nil {
			return nil, err
		}
		if candidate != nil {
			candidates = append(candidates, candidate)
		}
	}

	selected, err := SelectLatestCandidates(candidates, cursor, maxItems, includeFailed)
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// Fetch 按候选顺序产出完整批次（code 候选触发物化）。
// Python: github.py:1185-1247 fetch
func (s *GitHubFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	token := strings.TrimSpace(s.config.Credentials["token"])
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		batch := &FetchBatch{BatchID: "batch-0", NextCursor: nextCursor}
		return yield(batch)
	}
	for index := 0; index < len(candidates); index += githubBatchSize {
		end := index + githubBatchSize
		if end > len(candidates) {
			end = len(candidates)
		}
		chunk := candidates[index:end]
		items := make([]RawChangeItem, 0, len(chunk))
		successOffsets := make([]int, 0, len(chunk))
		failures := make([]map[string]any, 0)
		var materializedPath *string
		var materializedRevision *string
		for offset, candidate := range chunk {
			item, itemRef, err := githubValidatedFetchCandidate(candidate)
			if err != nil {
				return err
			}
			if lane, _ := candidate["resource_lane"].(string); lane == "code" {
				owner := sourceString(candidate, "owner")
				repo := sourceString(candidate, "repo")
				headSHA := sourceString(candidate, "head_sha")
				if err := s.materializeCode(ctx, runID, owner, repo, headSHA, token); err != nil {
					if !IsCandidateReadError(err) {
						return err
					}
					failures = append(failures, map[string]any{
						"offset":   offset,
						"item_ref": itemRef,
						"code":     StatusCodeContextProactiveFetchExecutionError.Code(),
						"message":  "条目读取或解析失败",
					})
					continue
				}
				pathValue := sourceString(candidate, "materialized_source_path")
				materializedPath = &pathValue
				materializedRevision = &headSHA
			}
			items = append(items, *item)
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:                fmt.Sprintf("batch-%d", index/githubBatchSize),
			Items:                  items,
			AttemptedCount:         len(chunk),
			SuccessOffsets:         successOffsets,
			Failures:               failures,
			NextCursor:             nextCursor,
			MaterializedSourcePath: materializedPath,
			MaterializedRevision:   materializedRevision,
		}
		if err := yield(batch); err != nil {
			return err
		}
	}
	return nil
}

// materializeCode 物化代码快照（下载 zipball → 解压 → 写 marker）。
// Python: github.py:1248-1268 _materialize_code
func (s *GitHubFetchService) materializeCode(ctx context.Context, runID string, owner string, repo string, headSHA string, token string) error {
	root, err := githubServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return err
	}
	candidate := filepath.Join(root, "candidate")
	if err := githubValidateLayout(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return githubFetchError("GitHub materialized path is not a directory", err)
	}
	if err := githubRemoveTree(candidate); err != nil {
		return err
	}
	archive, err := githubDownloadArchive(ctx,
		fmt.Sprintf("%s/repos/%s/%s/zipball/%s", githubAPIRoot, owner, repo, headSHA), token)
	if err != nil {
		// 失败路径清空候选（Python: except BaseError → _remove_tree(candidate)）
		_ = githubRemoveTree(candidate)
		return err
	}
	if err := os.Mkdir(candidate, 0o755); err != nil {
		_ = githubRemoveTree(candidate)
		return githubFetchError("GitHub archive cannot be safely extracted", err)
	}
	if err := githubExtractArchive(archive, candidate); err != nil {
		_ = githubRemoveTree(candidate)
		return err
	}
	if err := githubWriteMarker(candidate, runID, owner, repo, headSHA); err != nil {
		_ = githubRemoveTree(candidate)
		return err
	}
	return nil
}

// CommitRun 整个 run 成功后提交（GitHub provider 的物化目录即正式状态，无额外动作）。
// Python: github.py:1269-1285 commit_run
func (s *GitHubFetchService) CommitRun(ctx context.Context, runID string) error {
	_ = runID
	return nil
}

// AbortRun run 中止后丢弃物化候选。Python: github.py:1287-1303 abort_run
func (s *GitHubFetchService) AbortRun(ctx context.Context, runID string) error {
	_ = runID
	root, err := githubServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return err
	}
	return githubDiscardCandidate(root)
}

// sourceString 源映射字符串读取（缺失回空串）。
func sourceString(source map[string]any, key string) string {
	value, _ := source[key].(string)
	return value
}

// sourceStringList 源映射字符串列表读取（非列表 → 空表）。
// Python: github.py:1001-1002 resources 解析
func sourceStringList(source map[string]any, key string) []string {
	raw, ok := source[key].([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		result = append(result, fmt.Sprintf("%v", item))
	}
	return result
}

// containsString 由 config.go 提供（复用既有实现）。
