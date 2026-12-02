// chroma-probe 分模式探针：把 Upsert 的数据维度拆开逐项验证——
// 定位"读 NULL"崩在哪个序列化分支（文本/向量/元数据/文档ID组合）。
// 用法：chroma-probe.exe <持久化目录> <mode>
//   mode = emb     仅向量（无文本）
//   mode = text    仅文本（无向量，consistent_hash EF 纯 SHA256）
//   mode = meta    向量 + 元数据
//   mode = docid   向量 + UUID 文档 ID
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
	mode := "emb"
	if len(os.Args) > 2 {
		mode = os.Args[2]
	}
	persistDir := "."
	if len(os.Args) > 1 {
		persistDir = os.Args[1]
	}
	_ = os.MkdirAll(persistDir, 0o755)
	abs, _ := filepath.Abs(persistDir)
	step("persist dir = %s  mode = %s", abs, mode)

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

	step("阶段3(" + mode + "): Upsert")
	opts := []v2.CollectionAddOption{v2.WithIDs("id-1")}
	switch mode {
	case "emb":
		opts = append(opts, v2.WithEmbeddings(embeddings.NewEmbeddingFromFloat32([]float32{0.1, 0.2, 0.3, 0.4})))
	case "text":
		opts = append(opts, v2.WithTexts("chroma probe text payload"))
	case "meta":
		opts = append(opts,
			v2.WithEmbeddings(embeddings.NewEmbeddingFromFloat32([]float32{0.1, 0.2, 0.3, 0.4})),
			v2.WithMetadatas(v2.NewMetadata(v2.NewStringAttribute("file_name", "doc.txt"))))
	case "docid":
		opts = append(opts,
			v2.WithIDs("fa06d8bd-17af-4346-92e2-0404f6a342b2"),
			v2.WithEmbeddings(embeddings.NewEmbeddingFromFloat32([]float32{0.1, 0.2, 0.3, 0.4})),
			v2.WithTexts("doc id smoke"))
	}
	err = col.Upsert(ctx, opts...)
	if err != nil {
		step("阶段3 失败: %v", err)
		os.Exit(13)
	}
	step("阶段3(" + mode + ") 完成——该数据维度不触发崩溃")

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
