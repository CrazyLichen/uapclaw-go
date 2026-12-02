// chroma-probe 独立探针：脱离服务进程，最小化调用链复现 chroma 嵌入式运行时
// 初始化（NewPersistentClient → CreateCollection → Upsert → Query）。
// 每阶段立即 flush 输出——若中途进程被原生层杀掉，最后一条输出即崩溃前最后一刻。
// 用法：chroma-probe.exe <持久化目录>
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/amikos-tech/chroma-go/pkg/api/v2"
	"github.com/amikos-tech/chroma-go/pkg/embeddings"
)

// step 阶段输出（立即 flush——原生崩溃时保证已输出内容落到终端）
func step(format string, args ...any) {
	fmt.Printf("[probe] "+format+"\n", args...)
	_ = os.Stdout.Sync()
}

func main() {
	ctx := context.Background()
	persistDir := "."
	if len(os.Args) > 1 {
		persistDir = os.Args[1]
	}
	_ = os.MkdirAll(persistDir, 0o755)
	abs, _ := filepath.Abs(persistDir)
	step("persist dir = %s", abs)

	step("阶段1: 创建 PersistentClient（首次 dlopen + Rust 运行时启动）")
	client, err := v2.NewPersistentClient(
		v2.WithPersistentPath(abs),
		v2.WithPersistentLibraryAutoDownload(false),
	)
	if err != nil {
		step("阶段1 失败: %v", err)
		os.Exit(11)
	}
	step("阶段1 完成")

	step("阶段2: GetOrCreateCollection（consistent_hash EF，对齐生产——不触发 ONNX 下载）")
	col, err := client.GetOrCreateCollection(ctx, "probe_collection",
		v2.WithEmbeddingFunctionCreate(embeddings.NewConsistentHashEmbeddingFunction()))
	if err != nil {
		step("阶段2 失败: %v", err)
		os.Exit(12)
	}
	step("阶段2 完成 collection=%s", col.Name())

	step("阶段3: Upsert 一条向量")
	err = col.Upsert(ctx,
		v2.WithIDs("probe-1"),
		v2.WithTexts("chroma probe smoke text"),
		v2.WithEmbeddings(embeddings.NewEmbeddingFromFloat32([]float32{0.1, 0.2, 0.3, 0.4})),
	)
	if err != nil {
		step("阶段3 失败: %v", err)
		os.Exit(13)
	}
	step("阶段3 完成")

	step("阶段4: Query 召回")
	_, err = col.Query(ctx, v2.WithQueryEmbeddings(embeddings.NewEmbeddingFromFloat32([]float32{0.1, 0.2, 0.3, 0.4})), v2.WithNResults(1))
	if err != nil {
		step("阶段4 失败: %v", err)
		os.Exit(14)
	}
	step("阶段4 完成")

	step("全部通过——chroma 嵌入式运行时在您的环境可正常工作")
	_ = client.Close()
}
