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

// ──────────────────────────── diff_status / turn_diff / discard / redo 测试辅助 ────────────────────────────

// serverDiffISO 将 Unix 秒转换为 ISO 8601 字符串（file_ops 时间戳格式）。
func serverDiffISO(timestamp float64) string {
	sec := int64(timestamp)
	nsec := int64((timestamp - float64(sec)) * 1e9)
	return time.Unix(sec, nsec).UTC().Format(time.RFC3339Nano)
}

// serverDiffFixture diff 测试夹具：真实 git 仓库 + code 项目 + 绑定会话 + 两轮 turn 文件改动。
type serverDiffFixture struct {
	t           *testing.T
	sessionsDir string
	server      *AgentServer
	repo        string
	project     *swarmsession.Project
	sessionID   string
	base        float64
	fileOpsPath string
}

// writeFileOps 覆盖写入该夹具的 file_ops 文件。
func (f *serverDiffFixture) writeFileOps(content map[string]any) {
	f.t.Helper()
	serverDiffWriteFileOps(f.t, f.fileOpsPath, content)
}

// serverDiffWriteFileOps 写入 file_ops JSON 文件。
func serverDiffWriteFileOps(t *testing.T, path string, content map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// setupServerDiffFixture 构造 diff 测试夹具。
// 仓库初始提交 a.txt="one\n"，工作区最终内容 "one\nfirst\nsecond\n"；
// 两轮 history：turn1（base）改 a.txt 为 "one\nfirst\n"，turn2（base+20）改为最终内容。
func setupServerDiffFixture(t *testing.T, sessionID string) *serverDiffFixture {
	t.Helper()
	sessionsDir, s := setupRebindTestEnv(t)
	repo := newServerGitRepo(t)
	serverGitWrite(t, filepath.Join(repo, "a.txt"), "one\nfirst\nsecond\n")
	proj := newServerGitProject(t, sessionID, repo)
	writeTestMetadata(t, sessionsDir, sessionID, map[string]any{
		"session_id":  sessionID,
		"channel_id":  "web",
		"title":       "diff",
		"project_id":  proj.ProjectID,
		"project_dir": repo,
		"work_mode":   "code",
	})
	base := 1736941800.0
	writeTestHistory(t, sessionsDir, sessionID, []map[string]any{
		{"role": "user", "content": "第一轮", "timestamp": base, "request_id": "req-1", "id": "u1"},
		{"role": "assistant", "content": "done", "timestamp": base + 10, "request_id": "req-1", "id": "a1"},
		{"role": "user", "content": "第二轮 修改 a.txt", "timestamp": base + 20, "request_id": "req-2", "id": "u2"},
		{"role": "assistant", "content": "done2", "timestamp": base + 30, "request_id": "req-2", "id": "a2"},
	})
	f := &serverDiffFixture{
		t:           t,
		sessionsDir: sessionsDir,
		server:      s,
		repo:        repo,
		project:     proj,
		sessionID:   sessionID,
		base:        base,
		fileOpsPath: filepath.Join(repo, ".agent_history", "file_ops_jiuwenswarm_"+sessionID+".json"),
	}
	f.writeFileOps(map[string]any{
		filepath.Join(repo, "a.txt"): []any{
			map[string]any{
				"action": "edit", "timestamp": serverDiffISO(base + 5),
				"old_content": "one\n", "new_content": "one\nfirst\n",
			},
			map[string]any{
				"action": "edit", "timestamp": serverDiffISO(base + 25),
				"old_content": "one\nfirst\n", "new_content": "one\nfirst\nsecond\n",
			},
		},
	})
	return f
}

// serverDiffTurn2ChangeSetID 通过 turn_diff 查询 turn 2 的稳定 change_set_id。
func serverDiffTurn2ChangeSetID(t *testing.T, f *serverDiffFixture) string {
	t.Helper()
	r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
		projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
			"project_id":    f.project.ProjectID,
			"session_id":    f.sessionID,
			"turn_index":    2,
			"include_hunks": false,
		})))
	require.True(t, r.ok, "payload=%+v", r.payload)
	changeSetID, _ := r.payload["change_set_id"].(string)
	require.NotEmpty(t, changeSetID)
	return changeSetID
}

// TestHandleProjectGitDiffStatus_工作区与LastTurn 验证 diff_status 聚合当前工作区与上一轮 diff。
func TestHandleProjectGitDiffStatus_工作区与LastTurn(t *testing.T) {
	f := setupServerDiffFixture(t, "diff-status-session")

	t.Run("默认摘要与last_turn", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"source":     "current",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, f.project.ProjectID, r.payload["project_id"])
		require.Equal(t, f.sessionID, r.payload["session_id"])
		require.Equal(t, "code", r.payload["work_mode"])
		_, ok := r.payload["generated_at"].(float64)
		require.True(t, ok, "generated_at 应为浮点时间戳")

		repoMap := r.payload["repo"].(map[string]any)
		require.Equal(t, true, repoMap["is_git"])
		require.Equal(t, f.repo, repoMap["repo_root"])
		require.Equal(t, "main", repoMap["branch"])
		require.NotEmpty(t, repoMap["head"])
		require.Equal(t, false, repoMap["transient"])
		require.Equal(t, false, repoMap["repo_is_parent_of_project"])

		current := r.payload["current"].(map[string]any)
		require.Equal(t, "working_tree", current["kind"])
		require.Equal(t, true, current["is_dirty"])
		require.Equal(t, map[string]any{}, current["files"], "默认 include_files=false 时 files 为空")
		currentStats := current["stats"].(map[string]any)
		require.Equal(t, 1, currentStats["files_changed"])
		require.Equal(t, 2, currentStats["lines_added"])
		require.Equal(t, 0, currentStats["lines_removed"])

		lastTurn := r.payload["last_turn"].(map[string]any)
		require.Equal(t, "conversation_turn", lastTurn["kind"])
		require.Equal(t, 2, lastTurn["turn_index"])
		require.Equal(t, "req-2", lastTurn["request_id"])
		require.Equal(t, "u2", lastTurn["user_message_id"])
		require.Equal(t, "a2", lastTurn["assistant_message_id"])
		require.Equal(t, "completed", lastTurn["status"])
		require.Contains(t, lastTurn["user_prompt_preview"], "第二轮")
		require.Contains(t, lastTurn["change_set_id"], "cs_"+f.sessionID+"_2_")
		lastStats := lastTurn["stats"].(map[string]any)
		require.Equal(t, 1, lastStats["files_changed"])
		require.Equal(t, 1, lastStats["lines_added"])
	})

	t.Run("include_files与include_hunks", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"include_hunks": true,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		current := r.payload["current"].(map[string]any)
		files := current["files"].(map[string]any)
		entry, ok := files["a.txt"].(map[string]any)
		require.True(t, ok, "current.files 应包含相对路径 a.txt，实际=%+v", files)
		require.Equal(t, "a.txt", entry["file_path"])
		require.Equal(t, "modified", entry["status"])
		require.Equal(t, "modified", entry["change_type"])
		require.Equal(t, true, entry["is_new_file"] == false && entry["is_deleted_file"] == false)
		require.Equal(t, 2, entry["lines_added"])
		require.Equal(t, 1, len(entry["hunks"].([]any)))
		lastTurn := r.payload["last_turn"].(map[string]any)
		lastFiles := lastTurn["files"].(map[string]any)
		lastEntry, ok := lastFiles["a.txt"].(map[string]any)
		require.True(t, ok, "last_turn.files 应包含 a.txt，实际=%+v", lastFiles)
		hunks := lastEntry["hunks"].([]any)
		require.Equal(t, 1, len(hunks))
		hunk := hunks[0].(map[string]any)
		require.Contains(t, hunk, "old_start")
		require.Contains(t, hunk, "old_lines")
		require.Contains(t, hunk, "new_start")
		require.Contains(t, hunk, "new_lines")
		require.Contains(t, hunk["lines"], "+second")
	})

	t.Run("无session_id时last_turn为空", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{
				"project_id": f.project.ProjectID,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Nil(t, r.payload["session_id"])
		require.NotNil(t, r.payload["current"])
		require.Nil(t, r.payload["last_turn"])
	})

	t.Run("非git目录回退", func(t *testing.T) {
		plainDir := t.TempDir()
		plainProj, _, err := swarmsession.CreateProjectChecked("plain-diff", plainDir, swarmsession.WorkModeCode)
		require.NoError(t, err)
		r := callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{
				"project_id": plainProj.ProjectID,
			})))
		require.True(t, r.ok, "非 git 目录应回退成功，payload=%+v", r.payload)
		repoMap := r.payload["repo"].(map[string]any)
		require.Equal(t, false, repoMap["is_git"])
		require.Equal(t, plainDir, repoMap["repo_root"])
		require.Nil(t, repoMap["branch"])
		require.Nil(t, repoMap["head"])
		require.Equal(t, false, repoMap["transient"])
		require.Nil(t, r.payload["current"])
	})

	t.Run("错误码", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{"project_id": "proj_missing"})))
		require.False(t, r.ok)
		require.Equal(t, "PROJECT_NOT_FOUND", r.payload["code"])
		require.Equal(t, "project not found", r.payload["error"])

		r = callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])

		r = callGit(f.server.handleProjectGitDiffStatus(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiffStatus, map[string]any{"project_id": "default_code"})))
		require.False(t, r.ok)
		require.Equal(t, "FORBIDDEN", r.payload["code"])
	})
}

// TestHandleProjectGitTurnDiffList_倒序绑定分页与错误码 验证 turn_diff_list 契约。
func TestHandleProjectGitTurnDiffList_倒序绑定与分页(t *testing.T) {
	f := setupServerDiffFixture(t, "turn-list-session")

	r := callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
		projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
			"project_id": f.project.ProjectID,
			"session_id": f.sessionID,
		})))
	require.True(t, r.ok, "payload=%+v", r.payload)
	require.Equal(t, f.project.ProjectID, r.payload["project_id"])
	require.Equal(t, f.sessionID, r.payload["session_id"])
	require.Equal(t, f.repo, r.payload["repo_root"])
	require.Equal(t, "main", r.payload["branch"])
	require.NotEmpty(t, r.payload["base_head"])
	require.Equal(t, 2, r.payload["total"])
	require.Equal(t, 0, r.payload["cursor"])
	require.Equal(t, 2, r.payload["next_cursor"])
	require.Equal(t, false, r.payload["has_more"])
	require.Equal(t, 50, r.payload["limit"])

	turns, ok := r.payload["turns"].([]map[string]any)
	require.True(t, ok, "turns 类型=%T", r.payload["turns"])
	require.Len(t, turns, 2)
	// 按时间倒序：最新在前，turn_index 保留原用户消息序号不重排
	require.Equal(t, 2, turns[0]["turn_index"])
	require.Equal(t, 1, turns[1]["turn_index"])
	require.Equal(t, "req-2", turns[0]["request_id"])
	require.Equal(t, "u2", turns[0]["user_message_id"])
	require.Equal(t, "a2", turns[0]["assistant_message_id"])
	require.Equal(t, "completed", turns[0]["status"])
	require.Equal(t, "req-1", turns[1]["request_id"])
	require.Equal(t, "u1", turns[1]["user_message_id"])
	require.Equal(t, "a1", turns[1]["assistant_message_id"])
	require.True(t, strings.HasPrefix(turns[0]["change_set_id"].(string), "cs_"+f.sessionID+"_2_"))
	require.True(t, strings.HasPrefix(turns[1]["change_set_id"].(string), "cs_"+f.sessionID+"_1_"))
	require.NotEmpty(t, turns[0]["timestamp"])
	require.Equal(t, "conversation_turn", turns[0]["kind"])
	require.Contains(t, turns[0]["user_prompt_preview"], "第二轮")
	files := turns[0]["files"].(map[string]any)
	entry := files["a.txt"].(map[string]any)
	require.Equal(t, 0, len(entry["hunks"].([]any)), "摘要不含 hunk")

	t.Run("分页", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"limit":      1,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		page := r.payload["turns"].([]map[string]any)
		require.Len(t, page, 1)
		require.Equal(t, 2, page[0]["turn_index"])
		require.Equal(t, 0, r.payload["cursor"])
		require.Equal(t, 1, r.payload["next_cursor"])
		require.Equal(t, true, r.payload["has_more"])
		require.Equal(t, 1, r.payload["limit"])

		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"limit":      1,
				"cursor":     1,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		page = r.payload["turns"].([]map[string]any)
		require.Len(t, page, 1)
		require.Equal(t, 1, page[0]["turn_index"])
		require.Equal(t, 1, r.payload["cursor"])
		require.Equal(t, 2, r.payload["next_cursor"])
		require.Equal(t, false, r.payload["has_more"])

		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"cursor":     5,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Len(t, r.payload["turns"].([]map[string]any), 0)
		require.Equal(t, 2, r.payload["cursor"])
		require.Equal(t, 2, r.payload["next_cursor"])
		require.Equal(t, false, r.payload["has_more"])
	})

	t.Run("非法limit与cursor回退默认", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"limit":      "abc",
				"cursor":     "xyz",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, 50, r.payload["limit"])
		require.Equal(t, 0, r.payload["cursor"])

		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"limit":      -3,
				"cursor":     -5,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, 50, r.payload["limit"])
		require.Equal(t, 0, r.payload["cursor"])
	})

	t.Run("错误码与绑定校验", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "session_id is required", r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": "proj_missing",
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"], "diff 读接口不转换 NOT_FOUND")
		require.Equal(t, "project not found", r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": "sess_missing_diff",
			})))
		require.False(t, r.ok)
		require.Equal(t, "SESSION_NOT_FOUND", r.payload["code"])
		require.Equal(t, "session not found: sess_missing_diff", r.payload["error"])

		writeTestMetadata(t, f.sessionsDir, "sess_unbound_diff", map[string]any{
			"session_id": "sess_unbound_diff",
			"title":      "unbound",
		})
		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": "sess_unbound_diff",
			})))
		require.False(t, r.ok)
		require.Equal(t, "SESSION_NOT_BOUND", r.payload["code"])
		require.Equal(t, "session has no project_id binding; cannot verify project ownership", r.payload["error"])

		writeTestMetadata(t, f.sessionsDir, "sess_other_diff", map[string]any{
			"session_id": "sess_other_diff",
			"project_id": "proj_other",
		})
		r = callGit(f.server.handleProjectGitTurnDiffList(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiffList, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": "sess_other_diff",
			})))
		require.False(t, r.ok)
		require.Equal(t, "PROJECT_SESSION_MISMATCH", r.payload["code"])
		require.Equal(t,
			"session_id does not belong to project_id: expected "+f.project.ProjectID+", got proj_other",
			r.payload["error"])
	})
}

// TestHandleProjectGitTurnDiff_查询与错误分支 验证 turn_diff 按 change_set_id/turn_index 查询。
func TestHandleProjectGitTurnDiff_查询与错误分支(t *testing.T) {
	f := setupServerDiffFixture(t, "turn-detail-session")

	r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
		projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
			"project_id": f.project.ProjectID,
			"session_id": f.sessionID,
			"turn_index": 2,
		})))
	require.True(t, r.ok, "payload=%+v", r.payload)
	require.Equal(t, f.project.ProjectID, r.payload["project_id"])
	require.Equal(t, f.sessionID, r.payload["session_id"])
	require.Equal(t, 2, r.payload["turn_index"])
	require.Equal(t, "conversation_turn", r.payload["kind"])
	require.Equal(t, "completed", r.payload["status"])
	require.Equal(t, "req-2", r.payload["request_id"])
	require.Equal(t, "u2", r.payload["user_message_id"])
	require.Equal(t, "a2", r.payload["assistant_message_id"])
	require.Equal(t, f.repo, r.payload["repo_root"])
	require.Equal(t, "main", r.payload["branch"])
	require.NotEmpty(t, r.payload["base_head"])
	changeSetID, _ := r.payload["change_set_id"].(string)
	require.True(t, strings.HasPrefix(changeSetID, "cs_"+f.sessionID+"_2_"))
	files := r.payload["files"].(map[string]any)
	entry := files["a.txt"].(map[string]any)
	hunks := entry["hunks"].([]any)
	require.Len(t, hunks, 1)
	hunk := hunks[0].(map[string]any)
	require.Contains(t, hunk["lines"], "+second")
	require.Contains(t, hunk, "old_start")

	t.Run("按change_set_id查询", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": changeSetID,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, 2, r.payload["turn_index"])
		require.Equal(t, changeSetID, r.payload["change_set_id"])
		files := r.payload["files"].(map[string]any)
		require.Len(t, files["a.txt"].(map[string]any)["hunks"].([]any), 1)
	})

	t.Run("宽松布尔控制hunks与files", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"turn_index":    2,
				"include_hunks": "false",
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		files := r.payload["files"].(map[string]any)
		entry := files["a.txt"].(map[string]any)
		require.Len(t, entry["hunks"].([]any), 0)
		require.Equal(t, "a.txt", entry["file_path"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"turn_index":    2,
				"include_files": false,
				"include_hunks": false,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Len(t, r.payload["files"].(map[string]any), 0)
	})

	t.Run("参数缺失与不存在", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "either change_set_id or turn_index (integer) is required", r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"turn_index": "abc",
			})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "session_id is required", r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": "cs_missing",
			})))
		require.False(t, r.ok)
		require.Equal(t, "CHANGE_SET_NOT_FOUND", r.payload["code"])
		require.Equal(t, "turn diff not found for cs_missing", r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"turn_index": 99,
			})))
		require.False(t, r.ok)
		require.Equal(t, "TURN_DIFF_NOT_FOUND", r.payload["code"])
		require.Equal(t, "turn diff not found for turn_index=99", r.payload["error"])
	})

	t.Run("历史过期", func(t *testing.T) {
		// 清空 file_ops，使轮次无法从日志重建，仅剩 change_sets 索引且快照丢失
		f.writeFileOps(map[string]any{})
		snapshotPath := filepath.Join(f.sessionsDir, f.sessionID, "change_sets", changeSetID+".json")
		require.NoError(t, os.Remove(snapshotPath))

		r := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": changeSetID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "DIFF_HISTORY_EXPIRED", r.payload["code"])
		require.Equal(t, "diff history expired for change_set_id="+changeSetID, r.payload["error"])

		r = callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"turn_index": 2,
			})))
		require.False(t, r.ok)
		require.Equal(t, "DIFF_HISTORY_EXPIRED", r.payload["code"])
		require.Equal(t, "diff history expired for turn_index=2", r.payload["error"])
	})
}

// TestHandleProjectGitDiscardRedo_真实写回与恢复 验证 discard/redo 真实文件操作与状态流转。
func TestHandleProjectGitDiscardRedo_真实写回与恢复(t *testing.T) {
	f := setupServerDiffFixture(t, "discard-redo-session")
	aPath := filepath.Join(f.repo, "a.txt")
	changeSetID := serverDiffTurn2ChangeSetID(t, f)

	t.Run("目标变化与校验错误", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": "cs_wrong",
			})))
		require.False(t, r.ok)
		require.Equal(t, "TURN_TARGET_CHANGED", r.payload["code"])
		require.Equal(t, "the requested change set is no longer the last modified turn; refresh history", r.payload["error"])
		_, hasResult := r.payload["result"]
		require.False(t, hasResult, "dual_merge 合并时剔除 result")

		r = callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "BAD_REQUEST", r.payload["code"])
		require.Equal(t, "session_id is required", r.payload["error"])

		r = callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": "proj_missing",
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOT_FOUND", r.payload["code"])
		require.Equal(t, "project not found", r.payload["error"])

		r = callGit(f.server.handleProjectGitRedoTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitRedoTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": "sess_missing_discard",
			})))
		require.False(t, r.ok)
		require.Equal(t, "SESSION_NOT_FOUND", r.payload["code"])
	})

	t.Run("discard写回旧内容并标记file_ops", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": changeSetID,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, f.sessionID, r.payload["session_id"])
		require.Equal(t, 2, r.payload["turn_index"])
		require.Equal(t, changeSetID, r.payload["change_set_id"])
		require.Equal(t, []string{aPath}, r.payload["restored_files"])
		require.Equal(t, []string{}, r.payload["deleted_files"])
		require.Equal(t, []map[string]any{}, r.payload["errors"])
		require.Equal(t, true, r.payload["file_ops_truncated"])
		require.Equal(t, false, r.payload["global_file_ops_truncated"])
		require.Equal(t, false, r.payload["partial"])

		content, err := os.ReadFile(aPath)
		require.NoError(t, err)
		require.Equal(t, "one\nfirst\n", string(content), "应写回 turn2 开始前内容")

		raw, err := os.ReadFile(f.fileOpsPath)
		require.NoError(t, err)
		var ops map[string]any
		require.NoError(t, json.Unmarshal(raw, &ops))
		entries := ops[aPath].([]any)
		require.Len(t, entries, 2)
		first := entries[0].(map[string]any)
		second := entries[1].(map[string]any)
		require.NotEqual(t, true, first["discarded_out"])
		require.Equal(t, true, second["discarded_out"])
		require.Equal(t, "one\nfirst\n", second["old_content"])
		require.Equal(t, "one\nfirst\nsecond\n", second["new_content"])

		detail := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"turn_index": 2,
			})))
		require.True(t, detail.ok, "payload=%+v", detail.payload)
		require.Equal(t, "discarded", detail.payload["status"])
	})

	t.Run("重复discard拒绝", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOTHING_TO_DISCARD", r.payload["code"])
		require.Equal(t, "last modified turn (index=2) is already discarded; nothing to discard", r.payload["error"])
	})

	t.Run("redo重新应用并清除标记", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitRedoTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitRedoTurnChanges, map[string]any{
				"project_id":    f.project.ProjectID,
				"session_id":    f.sessionID,
				"change_set_id": changeSetID,
			})))
		require.True(t, r.ok, "payload=%+v", r.payload)
		require.Equal(t, f.sessionID, r.payload["session_id"])
		require.Equal(t, 2, r.payload["turn_index"])
		require.Equal(t, changeSetID, r.payload["change_set_id"])
		require.Equal(t, []string{aPath}, r.payload["redone_files"])
		require.Equal(t, []string{}, r.payload["deleted_files"])
		require.Equal(t, []map[string]any{}, r.payload["errors"])
		require.Equal(t, false, r.payload["partial"])

		content, err := os.ReadFile(aPath)
		require.NoError(t, err)
		require.Equal(t, "one\nfirst\nsecond\n", string(content), "应重新应用 turn2 内容")

		raw, err := os.ReadFile(f.fileOpsPath)
		require.NoError(t, err)
		var ops map[string]any
		require.NoError(t, json.Unmarshal(raw, &ops))
		entries := ops[aPath].([]any)
		require.Len(t, entries, 2)
		second := entries[1].(map[string]any)
		require.NotEqual(t, true, second["discarded_out"])

		detail := callGit(f.server.handleProjectGitTurnDiff(context.Background(),
			projectReq(schema.ReqMethodProjectGitTurnDiff, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
				"turn_index": 2,
			})))
		require.True(t, detail.ok, "payload=%+v", detail.payload)
		require.Equal(t, "completed", detail.payload["status"])
	})

	t.Run("重复redo与非discarded状态拒绝", func(t *testing.T) {
		r := callGit(f.server.handleProjectGitRedoTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitRedoTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NOTHING_TO_REDO", r.payload["code"])
		require.Equal(t, "last turn (index=2) is not discarded (status=completed); nothing to redo", r.payload["error"])
	})
}

// TestHandleProjectGitDiscard_部分失败与无修改轮次 验证 PARTIAL_RESTORE_FAILED / REDO_HISTORY_MISSING 与空态。
func TestHandleProjectGitDiscard_部分失败与无修改轮次(t *testing.T) {
	t.Run("部分恢复失败", func(t *testing.T) {
		sessionsDir, s := setupRebindTestEnv(t)
		repo := newServerGitRepo(t)
		// 让 blocked 成为普通文件，blocked/child.txt 的父目录创建必然失败
		serverGitWrite(t, filepath.Join(repo, "blocked"), "not a dir\n")
		proj := newServerGitProject(t, "partial-discard", repo)
		sid := "partial-discard-session"
		writeTestMetadata(t, sessionsDir, sid, map[string]any{
			"session_id":  sid,
			"project_id":  proj.ProjectID,
			"project_dir": repo,
			"work_mode":   "code",
		})
		base := 1736941800.0
		writeTestHistory(t, sessionsDir, sid, []map[string]any{
			{"role": "user", "content": "第一轮", "timestamp": base, "request_id": "req-1", "id": "u1"},
			{"role": "assistant", "content": "done", "timestamp": base + 10, "request_id": "req-1", "id": "a1"},
			{"role": "user", "content": "第二轮", "timestamp": base + 20, "request_id": "req-2", "id": "u2"},
			{"role": "assistant", "content": "done2", "timestamp": base + 30, "request_id": "req-2", "id": "a2"},
		})
		blockedChild := filepath.Join(repo, "blocked", "child.txt")
		fileOpsPath := filepath.Join(repo, ".agent_history", "file_ops_jiuwenswarm_"+sid+".json")
		serverDiffWriteFileOps(t, fileOpsPath, map[string]any{
			blockedChild: []any{
				map[string]any{
					"action": "edit", "timestamp": serverDiffISO(base + 25),
					"old_content": "old\n", "new_content": "new\n",
				},
			},
		})

		r := callGit(s.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": proj.ProjectID,
				"session_id": sid,
			})))
		require.False(t, r.ok)
		require.Equal(t, "PARTIAL_RESTORE_FAILED", r.payload["code"])
		require.Equal(t, "partial failure: 1 file(s) failed to restore; file_ops not truncated, retryable", r.payload["error"])
		require.Equal(t, true, r.payload["partial"])
		require.Equal(t, []string{}, r.payload["restored_files"])
		require.Equal(t, []string{}, r.payload["deleted_files"])
		restoreErrors := r.payload["errors"].([]map[string]any)
		require.Len(t, restoreErrors, 1)
		require.Equal(t, blockedChild, restoreErrors[0]["file"])
		require.NotEmpty(t, restoreErrors[0]["error"])
		require.Equal(t, false, r.payload["file_ops_truncated"])
		require.Equal(t, nil, r.payload["change_set_id"])
		_, hasResult := r.payload["result"]
		require.False(t, hasResult, "dual_merge 合并时剔除 result")
	})

	t.Run("无修改轮次空态", func(t *testing.T) {
		f := setupServerDiffFixture(t, "no-mod-turn-session")
		f.writeFileOps(map[string]any{})

		r := callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NO_TURN_TO_DISCARD", r.payload["code"])
		require.Equal(t, "no turn to discard: session has no modified turns", r.payload["error"])

		r = callGit(f.server.handleProjectGitRedoTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitRedoTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "NO_TURN_TO_REDO", r.payload["code"])
		require.Equal(t, "no turn to redo: session has no modified turns", r.payload["error"])
	})

	t.Run("redo历史缺失", func(t *testing.T) {
		f := setupServerDiffFixture(t, "redo-missing-session")
		discard := callGit(f.server.handleProjectGitDiscardTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitDiscardTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.True(t, discard.ok, "payload=%+v", discard.payload)

		// 清空 file_ops：discarded 状态（快照）保留但无 discarded_out 条目
		f.writeFileOps(map[string]any{})
		r := callGit(f.server.handleProjectGitRedoTurnChanges(context.Background(),
			projectReq(schema.ReqMethodProjectGitRedoTurnChanges, map[string]any{
				"project_id": f.project.ProjectID,
				"session_id": f.sessionID,
			})))
		require.False(t, r.ok)
		require.Equal(t, "REDO_HISTORY_MISSING", r.payload["code"])
		require.Equal(t,
			"no redoable files found: file_ops for this discarded turn is missing or has no discarded_out entries; discarded status preserved",
			r.payload["error"])
		require.Equal(t, f.sessionID, r.payload["session_id"])
		require.Equal(t, 2, r.payload["turn_index"])
		require.Equal(t, []string{}, r.payload["redone_files"])
		require.Equal(t, []string{}, r.payload["deleted_files"])
		require.Equal(t, []map[string]any{}, r.payload["errors"])
	})
}
