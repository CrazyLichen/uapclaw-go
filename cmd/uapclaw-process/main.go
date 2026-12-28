//go:build !test

// Package main 提供 uapclaw-process 命令入口。
//
// 这是一个与 uapclaw 并列的独立二进制，用于单 Agent 的一次性/交互式执行。
// 对应上游的两个 console script：
//
//	jiuwenswarm         = jiuwenswarm.channels.cli.main:main
//	jiuwenswarm-process = jiuwenswarm.channels.process_cli.main:main
//
// 参数解析与业务流程全部在 internal/swarm/channels/processcli 中，
// 本包只负责入口（规则 4：main.go 加 build tag 只放 main()，
// 可测试逻辑放 cmd.go）。
package main

import "os"

// main 运行进程入口并以其返回值作为退出码。
func main() {
	os.Exit(Execute())
}
