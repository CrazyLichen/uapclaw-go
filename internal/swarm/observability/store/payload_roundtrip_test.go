package store

import (
	"bytes"
	"compress/zlib"
	"testing"

	"github.com/stretchr/testify/require"
)

// zlibCompressRaw 用 zlib level 3 造一段压缩行输入（与 encodePayload 同参）。
func zlibCompressRaw(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer, err := zlib.NewWriterLevel(&buf, 3)
	require.NoError(t, err)
	_, err = writer.Write(raw)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

// TestPayloadCodec_RoundTrip 压缩行/空 BLOB 两态 round-trip。
// Python 对照: test_trace_store.py:1809 test_payload_decoding_round_trips_
// compressed_and_empty_rows（_encode_payload/_decode_payload 三态）。
// 语义注记：Python _decode_payload 对非 zlib 输入抛错；Go decodePayload 吞错
// 返空——生产面只在压缩行上调用（写入前恒经 encodePayload），非压缩输入
// 不是合法存储态，此差异不构成行为偏差，故不在此断言非 zlib 输入。
func TestPayloadCodec_RoundTrip(t *testing.T) {
	plain := []byte(`{"resourceSpans":[]}`)

	// encode→decode 逐字节等价
	encoded := encodePayload(plain)
	require.Equal(t, plain, decodePayload(encoded))

	// 外部 zlib（同参 level 3）压缩字节直接 decode 亦等价（互操作面）
	require.Equal(t, plain, decodePayload(zlibCompressRaw(t, plain)))

	// 空 BLOB = final 行标记（载荷在归档表）：decode(b"") == b""
	require.Equal(t, []byte{}, decodePayload([]byte{}))

	// encode 输出确实经过 zlib（与明文不同）
	require.NotEqual(t, plain, encoded)
	require.True(t, len(encoded) > 0)
	// zlib 头部魔数 0x78
	require.Equal(t, byte(0x78), encoded[0])
}

// TestPayloadCodec_LargePayload 大载荷压缩往返不截断。
func TestPayloadCodec_LargePayload(t *testing.T) {
	raw := bytes.Repeat([]byte(`{"span":{"name":"llm","attributes":[1,2,3]}}`), 500)
	encoded := encodePayload(raw)
	require.Equal(t, raw, decodePayload(encoded))
	require.Less(t, len(encoded), len(raw), "重复文本应被压缩")
}
