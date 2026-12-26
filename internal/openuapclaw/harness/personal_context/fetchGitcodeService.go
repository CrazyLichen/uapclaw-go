// GitCodeFetchService 服务半边：GitCode 仓库抓取与可选代码快照物化（git clone via askpass）。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/gitcode.py:801-1231
// （一比一移植；基建 helpers 见 fetchGitcode.go）。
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

// GitCodeFetchService 抓取一个 GitCode 仓库并按需物化选中的代码快照。
// Python: gitcode.py:801-803 GitCodeFetchService
type GitCodeFetchService struct {
	config *PersonalContextFetchServiceConfig
	home   string
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewGitcodeFetchService 缝1 工厂注册体。
func NewGitcodeFetchService(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error) {
	return &GitCodeFetchService{config: config, home: home}, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// PrepareRun 返回一次 run 的完整内存候选列表。
// Python: gitcode.py:804-996 prepare_run（步骤顺序一比一）
func (s *GitCodeFetchService) PrepareRun(ctx context.Context, runID string, runStartedAt time.Time,
	cursor map[string]any, includeFailed bool) ([]map[string]any, error) {
	_ = runID // Python: del run_id
	root, err := gitcodeServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return nil, err
	}
	if err := gitcodeDiscardCandidate(root); err != nil {
		return nil, err
	}
	if err := gitcodeDiscardCredentials(root); err != nil {
		return nil, err
	}
	if err := gitcodeValidateSelectionCursor(cursor); err != nil {
		return nil, err
	}
	pat := strings.TrimSpace(s.config.Credentials["pat"])
	if pat == "" {
		return nil, gitcodeFetchError("GitCode PAT is required", nil)
	}
	source := s.config.Source
	owner := strings.TrimSpace(sourceString(source, "owner"))
	repo := strings.TrimSpace(sourceString(source, "repo"))
	resources := sourceStringList(source, "resources")
	repositoryURL := fmt.Sprintf("%s/repos/%s/%s", gitcodeAPIRoot, owner, repo)

	metadataPayload, err := gitcodeRequestJSON(ctx, repositoryURL, pat, nil, false)
	if err != nil {
		return nil, err
	}
	metadata, err := gitcodeAsObject(metadataPayload, "repository metadata")
	if err != nil {
		return nil, err
	}
	defaultBranchRaw, ok := metadata["default_branch"].(string)
	if !ok || strings.TrimSpace(defaultBranchRaw) == "" {
		return nil, gitcodeFetchError("GitCode repository has no default branch", nil)
	}
	defaultBranch, err := gitcodeValidateBranch(defaultBranchRaw)
	if err != nil {
		return nil, err
	}
	headSHA, headSHAValid := gitcodeHeadSHA(metadata)
	headTime, headTimeValid := gitcodeHeadTime(metadata)
	needsExactHead := false
	for _, resource := range []string{"readme", "code"} {
		if containsString(resources, resource) {
			needsExactHead = true
			break
		}
	}
	mode, _ := s.config.TimeRange["mode"].(string)
	needsHeadTime := !headTimeValid && mode != "all"
	if needsExactHead && (!headSHAValid || needsHeadTime) {
		branchPayload, err := gitcodeRequestJSON(ctx,
			fmt.Sprintf("%s/branches/%s", repositoryURL, url.PathEscape(defaultBranch)),
			pat, nil, false)
		if err != nil {
			return nil, err
		}
		branch, err := gitcodeAsObject(branchPayload, "default branch")
		if err != nil {
			return nil, err
		}
		if !headSHAValid {
			headSHA, headSHAValid = gitcodeHeadSHA(branch)
		}
		if !headTimeValid {
			// headTimeValid 此分支后不再消费（后续仅用 headTime 字符串，
			// 对齐 Python head_time or None 语义）——赋值以消警
			headTime, headTimeValid = gitcodeHeadTime(branch)
			_ = headTimeValid
		}
	}

	candidates := make([]map[string]any, 0)
	if containsString(resources, "readme") {
		var readmePayload any
		var readmeFound bool
		for _, readmeName := range []string{"README.md", "README_CN.md", "README_zh.md"} {
			readmePayload, err = gitcodeRequestJSON(ctx,
				fmt.Sprintf("%s/contents/%s", repositoryURL, url.PathEscape(readmeName)),
				pat, map[string]any{"ref": defaultBranch}, true)
			if err != nil {
				return nil, err
			}
			if readmePayload != nil {
				readmeFound = true
				break
			}
		}
		if readmeFound {
			readmeObj, err := gitcodeAsObject(readmePayload, "README")
			if err != nil {
				return nil, err
			}
			if !headSHAValid {
				return nil, gitcodeFetchError("GitCode default branch has no valid head SHA", nil)
			}
			readmeText, err := gitcodeReadmeText(readmeObj)
			if err != nil {
				return nil, err
			}
			readmeText = gitcodeRewriteReadmeLinks(readmeText, owner, repo, headSHA)
			rawSnapshot := gitcodeJSONBytes(readmeObj)
			truncated := len(readmeText) > gitcodeMaxContentChars
			bounded := readmeText
			if truncated {
				bounded = readmeText[:gitcodeMaxContentChars]
			}
			title := fmt.Sprintf("%s/%s README", owner, repo)
			originalRef := candidateString(readmeObj, "html_url")
			if originalRef == "" {
				originalRef = fmt.Sprintf("%s/%s/%s/blob/%s/README.md", gitcodeWebRoot, owner, repo, url.PathEscape(defaultBranch))
			}
			item := &RawChangeItem{
				LogicalID:   fmt.Sprintf("gitcode:%s/%s:repository:readme", owner, repo),
				RevisionID:  gitcodeSHA256(readmeText),
				Operation:   "upsert",
				Title:       &title,
				Content:     &bounded,
				OriginalRef: originalRef,
				Metadata: map[string]any{
					"resource":             "readme",
					"repository":           fmt.Sprintf("gitcode:%s/%s", owner, repo),
					"default_branch":       defaultBranch,
					"content_truncated":    truncated,
					"raw_snapshot_omitted": rawSnapshot == nil,
				},
				RawSnapshot: rawSnapshot,
			}
			readmeCandidate, err := gitcodeCandidate(item, "readme", headTime, s.config.TimeRange, runStartedAt, nil)
			if err != nil {
				return nil, err
			}
			if readmeCandidate != nil {
				candidates = append(candidates, readmeCandidate)
			}
		}
	}

	// 三资源平铺发现（Python: gitcode.py:911-962，_list_resource 分页）
	for _, lane := range []struct {
		resource string
		endpoint string
		label    string
		isCommit bool
	}{{"issues", "issues", "issue", false}, {"pull_requests", "pulls", "pull_request", false}, {"commits", "commits", "commit", true}} {
		if !containsString(resources, lane.resource) {
			continue
		}
		payloads, err := s.listResource(ctx, repositoryURL, lane.endpoint, pat)
		if err != nil {
			return nil, err
		}
		for _, payload := range payloads {
			if lane.resource == "issues" && gitcodeIsPullRequestIssue(payload) {
				continue
			}
			identifier := payloadStringAny(payload, "number")
			if lane.isCommit {
				identifier = gitcodeCommitIdentifier(payload)
			} else if number, ok := payload["number"]; ok {
				identifier = fmt.Sprintf("%v", number)
			}
			if identifier == "" {
				continue
			}
			stableID := fmt.Sprintf("gitcode:%s/%s:%s:%s", owner, repo, lane.label, identifier)
			updatedAt := gitcodeResourceTime(payload, lane.isCommit)
			content := gitcodeResourceContent(payload, stableID, lane.isCommit)
			rawSnapshot := gitcodeJSONBytes(payload)
			truncated := len(content) > gitcodeMaxContentChars
			bounded := content
			if truncated {
				bounded = content[:gitcodeMaxContentChars]
			}
			title := firstNonEmptyString(payload["title"])
			if title == "" {
				lines := strings.SplitN(content, "\n", 2)
				if len(lines) > 0 && lines[0] != "" {
					title = lines[0]
				} else {
					title = stableID
				}
			}
			originalRef := firstNonEmptyString(payload["html_url"], payload["web_url"])
			if originalRef == "" {
				originalRef = fmt.Sprintf("%s/%s/%s", gitcodeWebRoot, owner, repo)
			}
			item := &RawChangeItem{
				LogicalID:   stableID,
				RevisionID:  gitcodeJSONDigest(payload),
				Operation:   "upsert",
				Title:       &title,
				Content:     &bounded,
				OriginalRef: originalRef,
				Metadata: map[string]any{
					"resource":             lane.resource,
					"repository":           fmt.Sprintf("gitcode:%s/%s", owner, repo),
					"number":               identifier,
					"updated_at":           updatedAt,
					"content_truncated":    truncated,
					"raw_snapshot_omitted": rawSnapshot == nil,
				},
				RawSnapshot: rawSnapshot,
			}
			resourceCandidate, err := gitcodeCandidate(item, lane.label, updatedAt, s.config.TimeRange, runStartedAt, nil)
			if err != nil {
				return nil, err
			}
			if resourceCandidate != nil {
				candidates = append(candidates, resourceCandidate)
			}
		}
	}

	// code 快照候选（Python: gitcode.py:964-996）
	if containsString(resources, "code") {
		if !headSHAValid {
			return nil, gitcodeFetchError("GitCode default branch has no valid head SHA", nil)
		}
		candidatePath, err := gitcodeCandidatePath(s.home, s.config.ServiceID)
		if err != nil {
			return nil, err
		}
		codePath := githubResolve(candidatePath)
		title := fmt.Sprintf("%s/%s code", owner, repo)
		content := fmt.Sprintf("GitCode repository code snapshot at commit %s.", headSHA)
		item := &RawChangeItem{
			LogicalID:   fmt.Sprintf("gitcode:%s/%s:repository:code", owner, repo),
			RevisionID:  headSHA,
			Operation:   "upsert",
			Title:       &title,
			Content:     &content,
			OriginalRef: fmt.Sprintf("%s/%s/%s/tree/%s", gitcodeWebRoot, owner, repo, headSHA),
			Metadata: map[string]any{
				"resource":                 "code",
				"repository":               fmt.Sprintf("gitcode:%s/%s", owner, repo),
				"default_branch":           defaultBranch,
				"head_sha":                 headSHA,
				"materialized_source_path": codePath,
			},
		}
		extra := map[string]any{
			"owner": owner, "repo": repo, "default_branch": defaultBranch,
			"head_sha": headSHA, "materialized_source_path": codePath,
		}
		codeCandidate, err := gitcodeCandidate(item, "code", headTime, s.config.TimeRange, runStartedAt, extra)
		if err != nil {
			return nil, err
		}
		if codeCandidate != nil {
			candidates = append(candidates, codeCandidate)
		}
	}

	maxItems := gitcodeDefaultMaxItems
	if s.config.MaxItemsPerRun != nil && *s.config.MaxItemsPerRun > 0 {
		maxItems = *s.config.MaxItemsPerRun
	}
	return gitcodeSelectFairCandidates(candidates, cursor, maxItems, includeFailed)
}

// Fetch 按候选顺序产出完整批次（code 候选触发 git 物化）。
// Python: gitcode.py:998-1059 fetch
func (s *GitCodeFetchService) Fetch(ctx context.Context, runID string, cursor map[string]any,
	candidates []map[string]any, yield func(*FetchBatch) error) error {
	pat := strings.TrimSpace(s.config.Credentials["pat"])
	var nextCursor map[string]any
	if cursor != nil {
		nextCursor = deepCopyMap(cursor)
	}
	if len(candidates) == 0 {
		return yield(&FetchBatch{BatchID: "batch-0", NextCursor: nextCursor})
	}
	for index := 0; index < len(candidates); index += gitcodeBatchSize {
		end := index + gitcodeBatchSize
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
			item, itemRef, err := gitcodeValidatedFetchCandidate(candidate)
			if err != nil {
				return err
			}
			if candidateString(candidate, "resource_lane") == "code" {
				owner := candidateString(candidate, "owner")
				repo := candidateString(candidate, "repo")
				defaultBranch := candidateString(candidate, "default_branch")
				headSHA := candidateString(candidate, "head_sha")
				if err := s.materializeCode(ctx, runID, owner, repo, defaultBranch, headSHA, pat); err != nil {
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
				pathValue := candidateString(candidate, "materialized_source_path")
				materializedPath = &pathValue
				materializedRevision = &headSHA
			}
			items = append(items, *item)
			successOffsets = append(successOffsets, offset)
		}
		batch := &FetchBatch{
			BatchID:                fmt.Sprintf("batch-%d", index/gitcodeBatchSize),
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

// listResource 分页拉取资源列表（去重 + 未推进守卫）。
// Python: gitcode.py:1061-1094 _list_resource
func (s *GitCodeFetchService) listResource(ctx context.Context, repositoryURL string, endpoint string, pat string) ([]map[string]any, error) {
	result := make([]map[string]any, 0)
	seenIDs := map[string]bool{}
	for page := 1; page <= 100; page++ {
		params := map[string]any{"page": page, "per_page": 100}
		if endpoint != "commits" {
			params["state"] = "all"
			params["sort"] = "updated"
			params["direction"] = "desc"
		}
		payload, err := gitcodeRequestJSON(ctx, fmt.Sprintf("%s/%s", repositoryURL, endpoint), pat, params, false)
		if err != nil {
			return nil, err
		}
		current, err := gitcodeAsList(payload, endpoint)
		if err != nil {
			return nil, err
		}
		if len(current) == 0 {
			return result, nil
		}
		advanced := false
		for _, item := range current {
			identifier := gitcodeCommitIdentifier(item)
			if identifier == "" {
				if number, ok := item["number"]; ok {
					identifier = fmt.Sprintf("%v", number)
				}
			}
			stable := identifier
			if stable == "" {
				stable = gitcodeJSONDigest(item)
			}
			if seenIDs[stable] {
				continue
			}
			seenIDs[stable] = true
			result = append(result, item)
			advanced = true
		}
		if !advanced {
			return nil, gitcodeFetchError(fmt.Sprintf("GitCode %s pagination did not advance", endpoint), nil)
		}
		if len(current) != 100 {
			return result, nil
		}
	}
	return nil, gitcodeFetchError(fmt.Sprintf("GitCode %s pagination exceeded the limit", endpoint), nil)
}

// materializeCode 物化代码快照（askpass git fetch 深度 1 → 树/工作区校验 → marker）。
// Python: gitcode.py:1096-1195 _materialize_code
func (s *GitCodeFetchService) materializeCode(ctx context.Context, runID string, owner string, repo string, defaultBranch string, headSHA string, pat string) error {
	userPayload, err := gitcodeRequestJSON(ctx, fmt.Sprintf("%s/user", gitcodeAPIRoot), pat, nil, false)
	if err != nil {
		return err
	}
	user, err := gitcodeAsObject(userPayload, "current user")
	if err != nil {
		return err
	}
	login := firstNonEmptyString(user["login"], user["username"])
	if strings.TrimSpace(login) == "" || containsControlCharacter(login) {
		return gitcodeFetchError("GitCode current user has no safe login", nil)
	}
	branch, err := gitcodeValidateBranch(defaultBranch)
	if err != nil {
		return err
	}
	if !gitcodeSHAPattern.MatchString(headSHA) {
		return gitcodeFetchError("GitCode target head SHA is invalid", nil)
	}

	root, err := gitcodeServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return err
	}
	candidate := filepath.Join(root, "candidate")
	credentialRun := filepath.Join(root, "credentials", gitcodeSHA256(runID)[:24])
	if err := gitcodeValidateLayout(root); err != nil {
		return err
	}
	if err := gitcodeDiscardCandidate(root); err != nil {
		return err
	}
	if err := gitcodeDiscardCredentials(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return gitcodeFetchError("GitCode materialized service path is not a directory", err)
	}
	if err := os.Mkdir(candidate, 0o755); err != nil {
		return gitcodeFetchError("GitCode materialized path is not a directory", err)
	}
	// finally：凭据目录必清（Python: finally → _discard_credentials(root)）
	defer func() { _ = gitcodeDiscardCredentials(root) }()
	environment, err := gitcodeWriteAskpass(credentialRun, strings.TrimSpace(login), pat)
	if err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	hooks := filepath.Join(credentialRun, "empty-hooks")
	if err := os.Mkdir(hooks, 0o755); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return gitcodeFetchError("GitCode credentials path is not a directory", err)
	}
	remoteURL := fmt.Sprintf("%s/%s/%s.git", gitcodeWebRoot, owner, repo)
	timeout := time.Duration(gitcodeRequestTimeoutSeconds) * time.Second
	run := func(args ...string) ([]byte, error) {
		return gitcodeRunGitCommand(ctx, gitcodeGitCommand(hooks, args...), candidate, environment, timeout)
	}
	// Python 步骤顺序（gitcode.py:1152-1176）：init → remote add → fetch →
	// rev-parse（比对）→ ls-tree（树校验）→ checkout → 工作区校验
	if _, err := run("init", "--quiet"); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	if _, err := run("remote", "add", "origin", remoteURL); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	if _, err := run("fetch", "--depth=1", "--no-tags", "--no-recurse-submodules", "origin", fmt.Sprintf("refs/heads/%s", branch)); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	fetchedHeadRaw, err := run("rev-parse", "FETCH_HEAD")
	if err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	fetchedHead := strings.TrimSpace(string(fetchedHeadRaw))
	if fetchedHead != headSHA {
		_ = gitcodeRemoveTree(candidate)
		return gitcodeFetchError("GitCode fetched HEAD does not match the REST target SHA", nil)
	}
	tree, err := run("ls-tree", "-r", "-z", "-l", "FETCH_HEAD")
	if err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	expectedFiles, _, err := gitcodeValidateGitTree(tree)
	if err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	if _, err := run("checkout", "--detach", "--force", "FETCH_HEAD"); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	actualFiles, _, err := gitcodeValidateWorktree(candidate)
	if err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	if actualFiles != expectedFiles {
		_ = gitcodeRemoveTree(candidate)
		return gitcodeFetchError("GitCode worktree file count does not match the Git tree", nil)
	}
	if err := gitcodeRemoveTree(filepath.Join(candidate, ".git")); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	if err := gitcodeWriteMarker(candidate, runID, owner, repo, headSHA); err != nil {
		_ = gitcodeRemoveTree(candidate)
		return err
	}
	return nil
}

// finishRun 收尾公共路径（marker 校验 + run 匹配后删除候选）。
// Python: gitcode.py:1197-1231 commit_run/abort_run 共享形态（两方法逐行相同，按规则 9 保留两份）
func (s *GitCodeFetchService) finishRun(ctx context.Context, runID string, failureMessage string) error {
	root, err := gitcodeServiceRoot(s.home, s.config.ServiceID)
	if err != nil {
		return err
	}
	candidate := filepath.Join(root, "candidate")
	if err := gitcodeValidateLayout(root); err != nil {
		return err
	}
	if _, statErr := os.Stat(candidate); os.IsNotExist(statErr) {
		gitcodePruneEmptyMaterializedRoots(root)
		return nil
	}
	marker, err := gitcodeReadMarker(candidate)
	if err != nil {
		return gitcodeFetchError("GitCode candidate marker is missing", err)
	}
	if marker["run_id"] != runID {
		return nil
	}
	if err := gitcodeRemoveTree(candidate); err != nil {
		return gitcodeFetchError(failureMessage, err)
	}
	gitcodePruneEmptyMaterializedRoots(root)
	return nil
}

// CommitRun 整个 run 成功后清理物化候选（对齐 Python commit_run：候选即快照，commit 即删除）。
// Python: gitcode.py:1197-1213 commit_run
func (s *GitCodeFetchService) CommitRun(ctx context.Context, runID string) error {
	return s.finishRun(ctx, runID, "GitCode candidate commit failed")
}

// AbortRun run 中止后丢弃物化候选。Python: gitcode.py:1215-1231 abort_run
func (s *GitCodeFetchService) AbortRun(ctx context.Context, runID string) error {
	return s.finishRun(ctx, runID, "GitCode candidate abort failed")
}

// payloadStringAny 任意值转字符串。
func payloadStringAny(payload map[string]any, key string) string {
	if value, ok := payload[key]; ok && value != nil {
		return fmt.Sprintf("%v", value)
	}
	return ""
}

// containsControlCharacter 是否含控制字符。
func containsControlCharacter(value string) bool {
	for _, character := range value {
		if character < 32 {
			return true
		}
	}
	return false
}
