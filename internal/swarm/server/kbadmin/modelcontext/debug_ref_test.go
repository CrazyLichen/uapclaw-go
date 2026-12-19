package modelcontext

import (
	"fmt"
	"testing"
)

func TestDebugRefExpansion(t *testing.T) {
	reg := NewRegistry(true)
	reg.RegisterSearchResults([]*SearchResult{{
		ID: "ck-1", KnowledgeID: "d1", KnowledgeBaseID: "kb1",
		KnowledgeTitle: "ESA9100手册", KnowledgeFilename: "esa.pdf", ChunkIndex: 0, ChunkType: "text",
	}})
	d := reg.StreamDecoder()
	out := d.Feed(`根据资料 <ref id="`)
	out += d.Feed(`chunk://1"/> 作答`)
	out += d.Flush()
	fmt.Printf("DEBUG-OUT: %q\n", out)
}
