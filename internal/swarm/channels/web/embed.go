package web

import "embed"

// ──────────────────────────── 全局变量 ────────────────────────────

// frontendDist 嵌入前端构建产物目录。
// 使用 go:embed 将 frontend/dist 目录下的所有文件嵌入二进制，
// 实现单二进制部署。开发模式下前端走 Vite dev server（5173），
// 生产模式下从嵌入的 FS 读取。
//
// all: 前缀必须：dist 产物不入库（2026-12-11 用户拍板），未构建时目录里只有
// .gitkeep——普通 embed 模式跳过点开头文件，会因无可匹配文件直接编译失败。
// .gitkeep 占位与全新构建语义配套（2026-12-13）：Makefile web-build 清空 dist
// 时保留该文件，vite 侧 emptyOutDir:false 防止构建误删（曾致 fresh clone 编译
// 失败）。未构建的二进制里前端是空壳（resolveDist 按占位语义 Warn，提示
// make web-build）。
//
//go:embed all:frontend/dist
var frontendDist embed.FS
