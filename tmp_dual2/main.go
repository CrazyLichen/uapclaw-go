// tmp_dual2 31.5w 复测对拍驱动：真实大文档 → 我们解析+切分链 → chunk dump 落盘。
// 用法：go run ./tmp_dual2 <input> <out> [chunk_size] [overlap]
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/reranker"
	kparser "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/indexing/processor/parser"
	kchunker "github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: tmp_dual2 <input> <out> [chunk_size] [overlap]")
		os.Exit(2)
	}
	in, out := os.Args[1], os.Args[2]
	size, overlap := 512, 80
	if len(os.Args) > 3 {
		size, _ = strconv.Atoi(os.Args[3])
	}
	if len(os.Args) > 4 {
		overlap, _ = strconv.Atoi(os.Args[4])
	}
	parser, perr := kparser.NewAutoParser(nil, nil)
	if perr != nil {
		panic(perr)
	}
	docs, err := parser.Parse(context.TODO(), in)
	if err != nil {
		panic(err)
	}
	var full []byte
	for _, d := range docs {
		full = append(full, []byte(d.Text+"\n")...)
	}
	chunks := kchunker.SplitDocText([]reranker.Document{{
		ID: "doc1", Text: string(full), Metadata: map[string]any{},
	}}, kchunker.ChunkerConfig{Type: "auto", ChunkSize: size, ChunkOverlap: overlap})
	var b strings.Builder
	fmt.Fprintf(&b, "GO chunks: %d\n", len(chunks))
	for i, c := range chunks {
		hdr, _ := c.Metadata["context_header"].(string)
		fmt.Fprintf(&b, "--- chunk[%d] len=%d header=%q\n%s\n", i, len(c.Text), hdr, c.Text)
	}
	if werr := os.WriteFile(out, []byte(b.String()), 0o644); werr != nil {
		panic(werr)
	}
	fmt.Printf("GO chunks: %d -> %s (text %d chars)\n", len(chunks), out, len(full))
}
