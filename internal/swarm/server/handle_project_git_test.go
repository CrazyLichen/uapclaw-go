package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// serverGitEnv 构造隔离的 git 测试进程环境（清除外部 GIT_* 污染）。
func serverGitEnv() []string {
	var env []string
	for _, item := range os.Environ() {
		name := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			name = item[:idx]
		}
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			continue
		}
		env = append(env, item)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// serverGitRun 在 dir 执行真实 git 命令，失败终止测试。
func serverGitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = serverGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// serverGitWrite 写测试文件（自动建父目录）。
func serverGitWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newServerGitRepo 创建带提交的临时 git 仓库（分支 main）。
func newServerGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	serverGitRun(t, dir, "init", "-b", "main")
	serverGitRun(t, dir, "config", "user.email", "tester@example.com")
	serverGitRun(t, dir, "config", "user.name", "Tester")
	serverGitWrite(t, filepath.Join(dir, "a.txt"), "one\n")
	serverGitRun(t, dir, "add", "a.txt")
	serverGitRun(t, dir, "commit", "-m", "init")
	return dir
}

// newServerGitProject 在隔离 store 登记 code 项目并返回实体。
func newServerGitProject(t *testing.T, projectID, dir string) *swarmsession.Project {
	t.Helper()
	proj, _, err := swarmsession.CreateProjectChecked("git-"+projectID, dir, swarmsession.WorkModeCode)
	require.NoError(t, err)
	return &proj
}

// gitCallResult 统一提取响应 payload 断言辅助。
type gitCallResult struct {
	ok      bool
	payload map[string]any
}

// callGit 调用 handler 并转换响应（handler 返回 error 视为测试失败）。
func callGit(resp *schema.AgentResponse, err error) gitCallResult {
	if err != nil {
		panic(err)
	}
	return gitCallResult{ok: resp.OK, payload: resp.Payload}
}

// gitDetail 提取结构化错误 payload 的 detail 子对象。
func gitDetail(t *testing.T, result gitCallResult) map[string]any {
	t.Helper()
	detail, ok := result.payload["detail"].(map[string]any)
	require.True(t, ok, "payload 缺少 detail: %+v", result.payload)
	return detail
}

// TestHandleProjectGitMethods_枚举合法 验证 12 个 Git RPC 方法登记 schema 合法集合。
func TestHandleProjectGitMethods_枚举合法(t *testing.T) {
	cases := map[string]schema.ReqMethod{
		"project.git.status":               schema.ReqMethodProjectGitStatus,
		"project.git.probe":                schema.ReqMethodProjectGitProbe,
		"project.git.init":                 schema.ReqMethodProjectGitInit,
		"project.git.switch_branch":        schema.ReqMethodProjectGitSwitchBranch,
		"project.git.create_branch":        schema.ReqMethodProjectGitCreateBranch,
		"project.git.commit":               schema.ReqMethodProjectGitCommit,
		"project.git.push":                 schema.ReqMethodProjectGitPush,
		"project.git.diff_status":          schema.ReqMethodProjectGitDiffStatus,
		"project.git.turn_diff_list":       schema.ReqMethodProjectGitTurnDiffList,
		"project.git.turn_diff":            schema.ReqMethodProjectGitTurnDiff,
		"project.git.discard_turn_changes": schema.ReqMethodProjectGitDiscardTurnChanges,
		"project.git.redo_turn_changes":    schema.ReqMethodProjectGitRedoTurnChanges,
	}
	for raw, want := range cases {
		if !schema.IsValid(raw) {
			t.Errorf("IsValid(%q) = false, want true", raw)
		}
		got, err := schema.ParseReqMethod(raw)
		if err != nil || got != want {
			t.Errorf("ParseReqMethod(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}
}

// TestHandleProjectGitDispatch_路由命中 验证核心 7 个 Git 方法经 handleMessage 分派到
// 执行平面 handler（非 unsupported/METHOD_NOT_FOUND）。
func TestHandleProjectGitDispatch_路由命中(t *testing.T) {
	methods := []schema.ReqMethod{
		schema.ReqMethodProjectGitStatus,
		schema.ReqMethodProjectGitProbe,
		schema.ReqMethodProjectGitInit,
		schema.ReqMethodProjectGitSwitchBranch,
		schema.ReqMethodProjectGitCreateBranch,
		schema.ReqMethodProjectGitCommit,
		schema.ReqMethodProjectGitPush,
	}
	for _, method := range methods {
		t.Run(string(method), func(t *testing.T) {
			s, transport := newTestServer(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			env := makeTestEnvelope(string(method), false)
			recvCh, err := transport.Recv()
			if err != nil {
				t.Fatalf("获取接收通道失败: %v", err)
			}
			go s.handleMessage(ctx, env)
			select {
			case data := <-recvCh:
				var m map[string]any
				if err := json.Unmarshal(data, &m); err != nil {
					t.Fatalf("响应 JSON 解码失败: %v", err)
				}
				resp := decodeProjectTestResponse(m)
				if resp.code == "METHOD_NOT_FOUND" || strings.Contains(resp.errText, "unsupported") {
					t.Fatalf("请求未分发到 git handler: %s", string(data))
				}
				if resp.errText == "" {
					t.Fatalf("空参数应返回业务错误: %s", string(data))
				}
			case <-time.After(2 * time.Second):
				t.Fatal("超时：未收到响应")
			}
		})
	}
}

// TestHandleProjectGitStatusAndProbe 验证 status/probe 载荷字段、错误码与 probe 持久化。
func TestHandleProjectGitStatusAndProbe(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	repo := newServerGitRepo(t)
	serverGitWrite(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
	serverGitWrite(t, filepath.Join(repo, "u.txt"), "u\n")
	proj := newServerGitProject(t, "proj_git_status", repo)

	t.Run("status完整字段", func(t *testing.T) {
		r := callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{"project_id": proj.ProjectID}), false))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, proj.ProjectID, r.payload["project_id"])
		require.Equal(t, proj.Name, r.payload["project_name"])
		require.Equal(t, repo, r.payload["project_dir"])
		require.Equal(t, "code", r.payload["work_mode"])
		repoMap := r.payload["repo"].(map[string]any)
		require.Equal(t, true, repoMap["is_git"])
		require.Equal(t, repo, repoMap["repo_root"])
		require.Equal(t, "main", repoMap["branch"])
		require.NotEmpty(t, repoMap["head"])
		require.Equal(t, false, repoMap["detached"])
		require.Equal(t, false, repoMap["transient"])
		require.Nil(t, repoMap["upstream"])
		tree := r.payload["working_tree"].(map[string]any)
		require.Equal(t, true, tree["is_dirty"])
		require.Equal(t, 0, tree["staged"])
		require.Equal(t, 1, tree["unstaged"])
		require.Equal(t, 1, tree["untracked"])
		require.Equal(t, 0, tree["conflicted"])
		branches := r.payload["branches"].(map[string]any)
		require.Equal(t, "main", branches["current"])
		require.Equal(t, []string{"main"}, branches["locals"])
		require.Equal(t, []string{}, branches["remotes"])
		_, ok := r.payload["generated_at"].(float64)
		require.True(t, ok, "generated_at 应为浮点时间戳")
	})

	t.Run("probe持久化快照", func(t *testing.T) {
		r := callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitProbe, map[string]any{"project_id": proj.ProjectID}), true))
		require.True(t, r.ok)
		refreshed := swarmsession.GetProjectByID(proj.ProjectID, true)
		require.Equal(t, "ready", refreshed.Git["status"])
		require.Equal(t, "main", refreshed.Git["branch"])
		require.Equal(t, true, refreshed.Git["is_dirty"])
	})

	t.Run("错误码", func(t *testing.T) {
		r := callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{"project_id": "proj_missing"}), false))
		require.False(t, r.ok)
		require.Equal(t, "PROJECT_NOT_FOUND", r.payload["code"])
		require.Equal(t, "project not found", r.payload["error"])

		r = callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitProbe, map[string]any{"project_id": "proj_missing"}), true))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])

		r = callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{}), false))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "project_id is required", r.payload["error"])

		r = callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{"project_id": "default_code"}), false))
		require.False(t, r.ok)
		require.Equal(t, "FORBIDDEN", r.payload["code"])
		require.Equal(t, "git operations not available for this project", r.payload["error"])
	})

	t.Run("非git目录结构化错误", func(t *testing.T) {
		plainDir := t.TempDir()
		plainProj, _, err := swarmsession.CreateProjectChecked("plain-git", plainDir, swarmsession.WorkModeCode)
		require.NoError(t, err)
		r := callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{"project_id": plainProj.ProjectID}), false))
		require.False(t, r.ok)
		require.Equal(t, "NOT_GIT_REPOSITORY", r.payload["code"])
		require.Equal(t, "not a git repository", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "NOT_GIT_REPOSITORY", detail["code"])
		require.Equal(t, "git rev-parse --show-toplevel", detail["command"])
		require.Equal(t, false, detail["retryable"])
		repoCtx := detail["repo"].(map[string]any)
		require.Equal(t, plainProj.ProjectID, repoCtx["project_id"])
		// probe 把错误状态持久化为 not_git。
		r = callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitProbe, map[string]any{"project_id": plainProj.ProjectID}), true))
		require.False(t, r.ok)
		require.Equal(t, "NOT_GIT_REPOSITORY", r.payload["code"])
		refreshed := swarmsession.GetProjectByID(plainProj.ProjectID, true)
		require.Equal(t, "not_git", refreshed.Git["status"])
	})

	t.Run("work模式项目拒绝", func(t *testing.T) {
		workProj, _, err := swarmsession.CreateProjectChecked("work-git", t.TempDir(), swarmsession.WorkModeWeb)
		require.NoError(t, err)
		r := callGit(s.handleProjectGitStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitStatus, map[string]any{"project_id": workProj.ProjectID}), false))
		require.False(t, r.ok)
		require.Equal(t, "FORBIDDEN", r.payload["code"])
	})
}

// TestHandleProjectGitInit RPC 验证 init 成功/自定义分支/错误形状与持久化。
func TestHandleProjectGitInit(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	dir := t.TempDir()
	proj := newServerGitProject(t, "proj_git_init", dir)

	r := callGit(s.handleProjectGitInit(context.Background(),
		projectReq(schema.ReqMethodProjectGitInit, map[string]any{"project_id": proj.ProjectID})))
	require.True(t, r.ok, "payload=%+v", r.payload)
	repoMap := r.payload["repo"].(map[string]any)
	require.Equal(t, true, repoMap["is_git"])
	require.Equal(t, "main", repoMap["branch"])
	require.Equal(t, dir, repoMap["repo_root"])
	tree := r.payload["working_tree"].(map[string]any)
	require.Equal(t, false, tree["is_dirty"])
	require.Equal(t, "code", r.payload["work_mode"])
	_, err := os.Stat(filepath.Join(dir, ".git"))
	require.NoError(t, err)
	refreshed := swarmsession.GetProjectByID(proj.ProjectID, true)
	require.Equal(t, "ready", refreshed.Git["status"])
	require.Equal(t, true, refreshed.Git["initialized_by_jiuwenswarm"])

	t.Run("自定义初始分支", func(t *testing.T) {
		dir2 := t.TempDir()
		proj2 := newServerGitProject(t, "proj_git_init2", dir2)
		r := callGit(s.handleProjectGitInit(context.Background(),
			projectReq(schema.ReqMethodProjectGitInit, map[string]any{
				"project_id": proj2.ProjectID, "initial_branch": " trunk ",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, "trunk", r.payload["repo"].(map[string]any)["branch"])
	})

	t.Run("非法分支名结构化错误", func(t *testing.T) {
		dir3 := t.TempDir()
		proj3 := newServerGitProject(t, "proj_git_init3", dir3)
		r := callGit(s.handleProjectGitInit(context.Background(),
			projectReq(schema.ReqMethodProjectGitInit, map[string]any{
				"project_id": proj3.ProjectID, "initial_branch": "bad..name",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BRANCH_INVALID", r.payload["code"])
		require.Equal(t, "invalid branch name", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "BRANCH_INVALID", detail["code"])
		require.Equal(t, "git check-ref-format --branch", detail["command"])
		_, statErr := os.Stat(filepath.Join(dir3, ".git"))
		require.True(t, os.IsNotExist(statErr))
	})

	t.Run("项目不存在", func(t *testing.T) {
		r := callGit(s.handleProjectGitInit(context.Background(),
			projectReq(schema.ReqMethodProjectGitInit, map[string]any{"project_id": "proj_missing"})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])
	})

	t.Run("空project_id", func(t *testing.T) {
		r := callGit(s.handleProjectGitInit(context.Background(),
			projectReq(schema.ReqMethodProjectGitInit, map[string]any{})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
	})
}

// TestHandleProjectGitBranch RPC 验证 switch_branch/create_branch 参数与响应形状。
func TestHandleProjectGitBranch(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	repo := newServerGitRepo(t)
	serverGitRun(t, repo, "branch", "feature")
	proj := newServerGitProject(t, "proj_git_branch", repo)

	t.Run("switch_branch成功", func(t *testing.T) {
		r := callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": " feature ",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["switched"])
		require.Equal(t, "main", r.payload["previous_branch"])
		require.Equal(t, "feature", r.payload["current_branch"])
		status := r.payload["status"].(map[string]any)
		require.Equal(t, "feature", status["repo"].(map[string]any)["branch"])
		// 切回 main 供后续用例使用。
		serverGitRun(t, repo, "checkout", "main")
	})

	t.Run("switch_branch错误", func(t *testing.T) {
		r := callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{"project_id": proj.ProjectID})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "branch is required", r.payload["error"])

		r = callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "nope",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BRANCH_NOT_FOUND", r.payload["code"])
		require.Equal(t, "branch not found", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "BRANCH_NOT_FOUND", detail["code"])
	})

	t.Run("require_clean阻止脏切换", func(t *testing.T) {
		serverGitWrite(t, filepath.Join(repo, "a.txt"), "one\ndirty\n")
		r := callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "feature", "require_clean": true,
			})))
		require.False(t, r.ok)
		require.Equal(t, "WORKTREE_DIRTY", r.payload["code"])
		// 未传 require_clean 时允许切换（即使工作区脏）。
		r = callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "feature",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		serverGitRun(t, repo, "checkout", "--", "a.txt")
		serverGitRun(t, repo, "checkout", "main")
	})

	t.Run("create_branch默认切换与start_point", func(t *testing.T) {
		r := callGit(s.handleProjectGitCreateBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitCreateBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "newb",
				"start_point": " main ",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["created"])
		require.Equal(t, true, r.payload["checked_out"])
		require.Equal(t, "newb", r.payload["branch"])
		status := r.payload["status"].(map[string]any)
		require.Equal(t, "newb", status["repo"].(map[string]any)["branch"])
		serverGitRun(t, repo, "checkout", "main")
	})

	t.Run("create_branch不切换", func(t *testing.T) {
		r := callGit(s.handleProjectGitCreateBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitCreateBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "side", "checkout": false,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, false, r.payload["checked_out"])
		status := r.payload["status"].(map[string]any)
		require.Equal(t, "main", status["repo"].(map[string]any)["branch"])
	})

	t.Run("create_branch错误", func(t *testing.T) {
		r := callGit(s.handleProjectGitCreateBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitCreateBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "main",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BRANCH_ALREADY_EXISTS", r.payload["code"])
		r = callGit(s.handleProjectGitCreateBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitCreateBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "evil", "start_point": "-x",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BRANCH_INVALID", r.payload["code"])
		require.Equal(t, "invalid start_point: -x", r.payload["error"])
	})

	t.Run("项目不存在与非法分支", func(t *testing.T) {
		r := callGit(s.handleProjectGitCreateBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitCreateBranch, map[string]any{
				"project_id": "proj_missing", "branch": "x",
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])
		r = callGit(s.handleProjectGitSwitchBranch(context.Background(),
			projectReq(schema.ReqMethodProjectGitSwitchBranch, map[string]any{
				"project_id": proj.ProjectID, "branch": "bad..name",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BRANCH_INVALID", r.payload["code"])
		detail := gitDetail(t, r)
		require.Equal(t, "git check-ref-format --branch", detail["command"])
	})
}

// TestHandleProjectGitCommit RPC 验证参数校验/默认 stage_all/路径模式/amend/错误 payload。
func TestHandleProjectGitCommit(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	repo := newServerGitRepo(t)
	proj := newServerGitProject(t, "proj_git_commit", repo)
	call := func(params map[string]any) gitCallResult {
		params["project_id"] = proj.ProjectID
		return callGit(s.handleProjectGitCommit(context.Background(),
			projectReq(schema.ReqMethodProjectGitCommit, params)))
	}

	t.Run("参数校验", func(t *testing.T) {
		cases := []struct {
			params map[string]any
			error  string
		}{
			{map[string]any{}, "message is required"},
			{map[string]any{"message": nil}, "message is required"},
			{map[string]any{"message": "   "}, "message must not be empty"},
			{map[string]any{"message": "m", "amend": "yes"}, "amend must be a JSON boolean (true/false), got str: 'yes'"},
			{map[string]any{"message": "m", "stage_all": "true"}, "stage_all must be a JSON boolean (true/false), got str: 'true'"},
			{map[string]any{"message": "m", "no_verify": 1}, "no_verify must be a JSON boolean (true/false), got int: 1.0"},
			{map[string]any{"message": "m", "paths": "x.txt"}, "paths must be an array of strings"},
			{map[string]any{"message": "m", "paths": []any{1}}, "paths[0] must be a string, got int: 1.0"},
			{map[string]any{"message": "m", "paths": []any{" "}}, "paths[0] must not be empty or whitespace"},
			{map[string]any{"message": "m", "paths": []any{}}, "paths is empty"},
			{map[string]any{"message": "m", "stage_all": true, "paths": []any{"a.txt"}}, "stage_all and paths are mutually exclusive"},
		}
		for _, tc := range cases {
			r := call(tc.params)
			require.False(t, r.ok, "params=%+v", tc.params)
			require.Equal(t, "BAD_REQUEST", r.payload["code"], "params=%+v", tc.params)
			require.Equal(t, tc.error, r.payload["error"], "params=%+v", tc.params)
		}
		r := call(map[string]any{"message": true})
		require.False(t, r.ok)
		require.Equal(t, "message must be a string, got bool: True", r.payload["error"])
	})

	t.Run("默认stage_all提交全部改动", func(t *testing.T) {
		serverGitWrite(t, filepath.Join(repo, "a.txt"), "one\nchanged\n")
		serverGitWrite(t, filepath.Join(repo, "u.txt"), "u\n")
		r := call(map[string]any{"message": "feat: default stage all"})
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["committed"])
		require.Equal(t, false, r.payload["amended"])
		hash, ok := r.payload["commit_hash"].(string)
		require.True(t, ok && hash != "")
		status := r.payload["status"].(map[string]any)
		require.Equal(t, false, status["working_tree"].(map[string]any)["is_dirty"])
		require.Equal(t, "feat: default stage all", serverGitRun(t, repo, "log", "-1", "--format=%s"))
		files := serverGitRun(t, repo, "show", "--name-only", "--format=", "HEAD")
		require.Contains(t, files, "u.txt")
	})

	t.Run("paths模式仅提交指定文件", func(t *testing.T) {
		serverGitWrite(t, filepath.Join(repo, "x.txt"), "x\n")
		serverGitWrite(t, filepath.Join(repo, "y.txt"), "y\n")
		r := call(map[string]any{"message": "only x", "paths": []any{"x.txt"}})
		require.True(t, r.ok, "payload=%+v", r.payload)
		files := serverGitRun(t, repo, "show", "--name-only", "--format=", "HEAD")
		require.Contains(t, files, "x.txt")
		require.NotContains(t, files, "y.txt")
		status := r.payload["status"].(map[string]any)
		require.Equal(t, true, status["working_tree"].(map[string]any)["is_dirty"])
	})

	t.Run("amend仅改message", func(t *testing.T) {
		before := serverGitRun(t, repo, "rev-list", "--count", "HEAD")
		r := call(map[string]any{"message": "amended message", "amend": true})
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["amended"])
		require.Equal(t, before, serverGitRun(t, repo, "rev-list", "--count", "HEAD"))
		require.Equal(t, "amended message", serverGitRun(t, repo, "log", "-1", "--format=%s"))
	})

	t.Run("无改动返回NOTHING_TO_COMMIT与detail", func(t *testing.T) {
		// 先清理未跟踪文件，保证工作区干净。
		_ = os.Remove(filepath.Join(repo, "y.txt"))
		r := call(map[string]any{"message": "empty", "stage_all": true})
		require.False(t, r.ok)
		require.Equal(t, "NOTHING_TO_COMMIT", r.payload["code"])
		require.Equal(t, "nothing to commit, staged area is empty", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "NOTHING_TO_COMMIT", detail["code"])
		require.Equal(t, "git diff --cached --quiet", detail["command"])
		require.Equal(t, false, detail["retryable"])
		require.Equal(t, 0, detail["exit_code"])
	})

	t.Run("no_verify跳过hook", func(t *testing.T) {
		hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
		serverGitWrite(t, hook, "#!/bin/sh\nexit 1\n")
		require.NoError(t, os.Chmod(hook, 0o755))
		serverGitWrite(t, filepath.Join(repo, "a.txt"), "one\nhook\n")
		r := call(map[string]any{"message": "hooked", "stage_all": true})
		require.False(t, r.ok)
		require.Equal(t, "GIT_COMMAND_FAILED", r.payload["code"])
		require.Equal(t, "git commit failed", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "GIT_COMMAND_FAILED", detail["code"])
		require.Contains(t, detail["hint"], "hooks")
		r = call(map[string]any{"message": "bypass", "stage_all": true, "no_verify": true})
		require.True(t, r.ok, "payload=%+v", r.payload)
	})

	t.Run("项目不存在与非法work_mode", func(t *testing.T) {
		r := callGit(s.handleProjectGitCommit(context.Background(),
			projectReq(schema.ReqMethodProjectGitCommit, map[string]any{
				"project_id": "proj_missing", "message": "m",
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])
		workProj, _, err := swarmsession.CreateProjectChecked("work-commit", t.TempDir(), swarmsession.WorkModeWeb)
		require.NoError(t, err)
		r = callGit(s.handleProjectGitCommit(context.Background(),
			projectReq(schema.ReqMethodProjectGitCommit, map[string]any{
				"project_id": workProj.ProjectID, "message": "m",
			})))
		require.False(t, r.ok)
		require.Equal(t, "FORBIDDEN", r.payload["code"])
	})
}

// TestHandleProjectGitPush RPC 验证 push 成功/默认 remote/远端分支/删除/校验错误。
func TestHandleProjectGitPush(t *testing.T) {
	_, s := setupRebindTestEnv(t)
	repo := newServerGitRepo(t)
	bare := t.TempDir()
	serverGitRun(t, bare, "init", "--bare", "-b", "main")
	serverGitRun(t, repo, "remote", "add", "origin", bare)
	proj := newServerGitProject(t, "proj_git_push", repo)
	call := func(params map[string]any) gitCallResult {
		params["project_id"] = proj.ProjectID
		return callGit(s.handleProjectGitPush(context.Background(),
			projectReq(schema.ReqMethodProjectGitPush, params)))
	}

	t.Run("push并设置upstream", func(t *testing.T) {
		r := call(map[string]any{"set_upstream": true})
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["pushed"])
		require.Equal(t, "origin", r.payload["remote"])
		require.Equal(t, "main", r.payload["branch"])
		require.Equal(t, false, r.payload["deleted"])
		require.Equal(t, true, r.payload["upstream_set"])
		status := r.payload["status"].(map[string]any)
		require.Equal(t, "origin/main", status["repo"].(map[string]any)["upstream"])
		head := serverGitRun(t, repo, "rev-parse", "HEAD")
		require.Equal(t, head, serverGitRun(t, bare, "rev-parse", "refs/heads/main"))
	})

	t.Run("默认remote与显式branch推送及删除", func(t *testing.T) {
		serverGitRun(t, repo, "branch", "feature")
		r := call(map[string]any{"branch": " feature "})
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, "feature", r.payload["branch"])
		require.Equal(t, "feature", serverGitRun(t, bare, "rev-parse", "--abbrev-ref", "refs/heads/feature"))
		r = call(map[string]any{"branch": "feature", "delete": true})
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, true, r.payload["deleted"])
		cmd := exec.Command("git", "rev-parse", "--verify", "refs/heads/feature")
		cmd.Dir = bare
		cmd.Env = serverGitEnv()
		require.Error(t, cmd.Run(), "远端 feature 应已删除")
	})

	t.Run("参数校验", func(t *testing.T) {
		r := call(map[string]any{"set_upstream": "true"})
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "set_upstream must be a JSON boolean (true/false), got str: 'true'", r.payload["error"])

		r = call(map[string]any{"force": "yes"})
		require.False(t, r.ok)
		require.Contains(t, r.payload["error"], "force must be a JSON boolean")

		r = call(map[string]any{"delete": 1})
		require.False(t, r.ok)
		require.Contains(t, r.payload["error"], "delete must be a JSON boolean")

		r = call(map[string]any{"branch": 123})
		require.False(t, r.ok)
		require.Equal(t, "branch must be a string, got int: 123.0", r.payload["error"])

		r = call(map[string]any{"delete": true, "set_upstream": true})
		require.False(t, r.ok)
		require.Equal(t, "delete is mutually exclusive with set_upstream and force", r.payload["error"])

		r = call(map[string]any{"remote": "-bad"})
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "invalid remote: -bad", r.payload["error"])
	})

	t.Run("remote不存在与detached", func(t *testing.T) {
		r := call(map[string]any{"remote": "missing"})
		require.False(t, r.ok)
		require.Equal(t, "REMOTE_NOT_FOUND", r.payload["code"])
		require.Equal(t, "remote not found: missing", r.payload["error"])
		detail := gitDetail(t, r)
		require.Equal(t, "REMOTE_NOT_FOUND", detail["code"])
		require.Equal(t, "git remote get-url missing", detail["command"])

		serverGitRun(t, repo, "checkout", "--detach", "HEAD")
		r = call(map[string]any{})
		require.False(t, r.ok)
		require.Equal(t, "DETACHED_HEAD", r.payload["code"])
		require.Equal(t, "detached HEAD, cannot push without explicit branch", r.payload["error"])
		serverGitRun(t, repo, "checkout", "main")
	})

	t.Run("项目错误码", func(t *testing.T) {
		r := callGit(s.handleProjectGitPush(context.Background(),
			projectReq(schema.ReqMethodProjectGitPush, map[string]any{})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "project_id is required", r.payload["error"])
		r = callGit(s.handleProjectGitPush(context.Background(),
			projectReq(schema.ReqMethodProjectGitPush, map[string]any{"project_id": "proj_missing"})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])
		workProj, _, err := swarmsession.CreateProjectChecked("work-push", t.TempDir(), swarmsession.WorkModeWeb)
		require.NoError(t, err)
		r = callGit(s.handleProjectGitPush(context.Background(),
			projectReq(schema.ReqMethodProjectGitPush, map[string]any{"project_id": workProj.ProjectID})))
		require.False(t, r.ok)
		require.Equal(t, "FORBIDDEN", r.payload["code"])
	})
}
