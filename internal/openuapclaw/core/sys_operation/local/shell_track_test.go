//go:build test

package local

import (
	"context"
	"testing"
	"time"

	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
)

// TestExecuteCmd_进程运行期间即可被登记 回归（M-12）：
// shell 进程必须在运行期间就登记到注册表（Start 之后、Wait 之前），
// 否则取消/KillProcess 打不到正在跑的命令。
// 旧实现把 Start 打包在 Invoke 里，登记只能发生在 Invoke 返回之后（进程早结束）。
func TestExecuteCmd_进程运行期间即可被登记(t *testing.T) {
	shellOp := NewLocalShellOperation(nil).(*LocalShellOperation)
	ctx := sysop.SetShellSessionID(context.Background(), "m12-track-session")

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = shellOp.ExecuteCmd(ctx, `python3 -c "import time; time.sleep(2)"`, sysop.WithShellTimeout(10))
	}()

	// 轮询等待进程出现在注册表里（应该很快，因为 Start 后立即登记）
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var found bool
	for !found {
		select {
		case <-deadline:
			t.Fatal("进程运行期间未出现在 shell 进程注册表（M-12 未修复）")
			return
		case <-ticker.C:
			for _, info := range sysop.DefaultRegistry.ListProcesses() {
				if info.SessionID == "m12-track-session" {
					found = true
					break
				}
			}
		}
	}
	<-done // 等命令结束，避免泄漏
}
