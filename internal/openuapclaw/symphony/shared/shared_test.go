package shared

import (
	"errors"
	"reflect"
	"testing"
)

// TestIsS3URI_scheme判定 对齐 storage.py:37 is_s3_uri
func TestIsS3URI_scheme判定(t *testing.T) {
	yes := []string{"s3://bucket/key", "obs://bucket/key", "S3://bucket", " s3://bucket/a/b "}
	for _, v := range yes {
		if !IsS3URI(v) {
			t.Fatalf("IsS3URI(%q)=false want true", v)
		}
	}
	no := []string{"file:///tmp/x", "https://example.com", "", "bucket/key"}
	for _, v := range no {
		if IsS3URI(v) {
			t.Fatalf("IsS3URI(%q)=true want false", v)
		}
	}
}

// TestParseS3URI_解析与校验 对齐 parse_s3_uri（大小写 scheme、缺 bucket、require_key）
func TestParseS3URI_解析与校验(t *testing.T) {
	loc, err := ParseS3URI("OBS://MyBucket/a/b/c.json", false)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if loc.Scheme != "obs" || loc.Bucket != "MyBucket" || loc.Key != "a/b/c.json" {
		t.Fatalf("解析=%+v", loc)
	}
	if loc.URI() != "obs://MyBucket/a/b/c.json" {
		t.Fatalf("URI=%q", loc.URI())
	}
	// 缺 bucket
	if _, err := ParseS3URI("s3:///key", false); err == nil {
		t.Fatal("缺 bucket 应报错")
	}
	// 非法 scheme
	if _, err := ParseS3URI("http://bucket/key", false); err == nil {
		t.Fatal("非法 scheme 应报错")
	}
	// require_key
	if _, err := ParseS3URI("s3://bucket", true); err == nil {
		t.Fatal("require_key 缺 key 应报错")
	}
	root, err := ParseS3URI("s3://bucket", false)
	if err != nil {
		t.Fatalf("无 key 合法: %v", err)
	}
	if root.URI() != "s3://bucket" {
		t.Fatalf("根 URI=%q", root.URI())
	}
}

// TestJoinS3URI_拼接语义 对齐 join_s3_uri：段去斜杠、base key 保留
func TestJoinS3URI_拼接语义(t *testing.T) {
	joined, err := JoinS3URI("s3://b/base/", "a", "/c/", "d.json")
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if joined != "s3://b/base/a/c/d.json" {
		t.Fatalf("join=%q", joined)
	}
	// 空 base key
	joined2, err := JoinS3URI("s3://b", "x")
	if err != nil || joined2 != "s3://b/x" {
		t.Fatalf("join2=%q err=%v", joined2, err)
	}
	// 空段全部过滤 → 仅 base key
	joined3, err := JoinS3URI("s3://b/key", "")
	if err != nil || joined3 != "s3://b/key" {
		t.Fatalf("join3=%q err=%v", joined3, err)
	}
}

// TestDataTypeVocabulary_子类型与喂入 对齐 is_subtype/can_feed_by_type
func TestDataTypeVocabulary_子类型与喂入(t *testing.T) {
	v := DefaultVocabulary()
	if !v.IsSubtype("markdown", "text") || !v.IsSubtype("markdown", "file") || !v.IsSubtype("png", "image") {
		t.Fatal("直接子类型判定异常")
	}
	if !v.IsSubtype("mp4", "file") || v.IsSubtype("text", "markdown") {
		t.Fatal("传递/反向判定异常")
	}
	if !v.CanFeedByType("json", "json") {
		t.Fatal("同型可喂")
	}
	if !v.CanFeedByType("markdown", "text") {
		t.Fatal("carrier→text 应可喂")
	}
	if !v.CanFeedByType("text", "markdown") {
		t.Fatal("text→markup 应可喂")
	}
	if v.CanFeedByType("unknown", "text") || v.CanFeedByType("text", "unknown") {
		t.Fatal("unknown 不可喂")
	}
	if !v.CanFeedByType("json", "yaml") {
		t.Fatal("结构化文本互喂应可")
	}
}

// TestInferFromIOSemantics_URL识别 对齐 infer_from_io_semantics
func TestInferFromIOSemantics_URL识别(t *testing.T) {
	if got := InferFromIOSemantics("download_url", "the file"); got == nil || got.DataType != "url" {
		t.Fatalf("URL 推断=%v", got)
	}
	if got := InferFromIOSemantics("count", "number of items"); got != nil {
		t.Fatalf("非 URL 应返回 nil=%v", got)
	}
	if got := InferFromIOSemantics("endpoint_uri", "remote address"); got == nil || got.DataType != "url" {
		t.Fatalf("uri 后缀推断=%v", got)
	}
}

// TestSanitizeMetadata_分支矩阵 对齐 identity.py 各判定函数的分支
func TestSanitizeMetadata_分支矩阵(t *testing.T) {
	in := map[string]any{
		"token":            "t1",                             // 精确 token → 删
		"access_token":     "t2",                             // credential token → 删
		"max_tokens":       512,                              // safe token → 保留
		"total_tokens":     7,                                // quantity tokens → 保留
		"token_count":      3,                                // safe token（在名单）→ 保留
		"billing_token":    "t3",                             // token 字段但非凭据非安全 → sha256
		"password":         "p",                              // 敏感键 → 删
		"credentials_file": "x",                              // 子串 credential → 删
		"cache_key":        "ck",                             // safe key → 保留
		"secret_key":       "sk",                             // credential key → 删
		"routing_key":      "rk",                             // safe key → 保留
		"unique_key":       "uk",                             // key 字段非凭据 → sha256
		"base_url":         "https://API.example.com:443/a/", // endpoint → 归一哈希
		"plain":            "ok",
		"nested":           map[string]any{"password": "p", "keep": 1},
	}
	out := SanitizeMetadata(in)
	checks := map[string]struct{ wantExist bool }{
		"token": {false}, "access_token": {false}, "max_tokens": {true},
		"total_tokens": {true}, "token_count": {true}, "billing_token_sha256": {true},
		"password": {false}, "credentials_file": {false}, "cache_key": {true},
		"secret_key": {false}, "routing_key": {true}, "unique_key_sha256": {true},
		"base_url_sha256": {true}, "plain": {true},
	}
	for key, want := range checks {
		_, exists := out[key]
		if exists != want.wantExist {
			t.Fatalf("键 %s 存在性=%v want %v", key, exists, want.wantExist)
		}
	}
	nested := out["nested"].(map[string]any)
	if _, ok := nested["password"]; ok {
		t.Fatal("嵌套 password 应删除")
	}
	if nested["keep"] != 1 {
		t.Fatalf("嵌套保留=%v", nested["keep"])
	}
	// 端点哈希确定性 + 归一化（默认端口去、大小写小写、尾斜杠去）
	if EndpointSHA256("https://api.example.com/a") != EndpointSHA256("https://API.example.com:443/a/") {
		t.Fatal("端点归一化哈希应一致")
	}
}

// TestStableMetadataSHA256_键序无关 对齐 sort_keys + ensure_ascii=False
func TestStableMetadataSHA256_键序无关(t *testing.T) {
	a := map[string]any{"x": 1, "y": map[string]any{"b": 2, "a": 3}}
	b := map[string]any{"y": map[string]any{"a": 3, "b": 2}, "x": 1}
	if StableMetadataSHA256(a) != StableMetadataSHA256(b) {
		t.Fatal("键序不同应产出相同哈希")
	}
	// 浮点 Python repr 语义（1.0 → "1.0"）
	if StableMetadataSHA256(1.0) == StableMetadataSHA256(1.01) {
		t.Fatal("浮点哈希应区分")
	}
}

// TestNormalizeMetadataKey_形态 对齐 camel 边界 + 非字母数字归一
func TestNormalizeMetadataKey_形态(t *testing.T) {
	cases := map[string]string{
		"apiKey":     "api_key",
		"API Key":    "api_key",
		"api--key!!": "api_key",
		"_a_":        "a",
		"plain":      "plain",
	}
	for in, want := range cases {
		if got := NormalizeMetadataKey(in); got != want {
			t.Fatalf("NormalizeMetadataKey(%q)=%q want %q", in, got, want)
		}
	}
}

// TestNaming_Cases 对齐 naming.py camel/pascal/path/casefold
func TestNaming_Cases(t *testing.T) {
	if ToCamelCase("skill_branch-explore") != "skillBranchExplore" {
		t.Fatalf("camel=%q", ToCamelCase("skill_branch-explore"))
	}
	if ToCamelCase("SkillBranch") != "skillBranch" {
		t.Fatalf("camel from pascal=%q", ToCamelCase("SkillBranch"))
	}
	if ToPascalCase("my tool.name") != "MyToolName" {
		t.Fatalf("pascal=%q", ToPascalCase("my tool.name"))
	}
	if ToCamelPath("a.b.c") != "a.b.c" || ToCamelPath("my_tools.paths") != "myTools.paths" {
		t.Fatal("camel path 异常")
	}
	if ToPascalPath("my_tools.paths") != "MyTools.Paths" {
		t.Fatal("pascal path 异常")
	}
	if ToCamelCase("") != "" {
		t.Fatal("空输入应返回空串")
	}
}

// TestNaming_NameKeyAndDistance 对齐 normalize_name_key + fuzzy_name_distance
func TestNaming_NameKeyAndDistance(t *testing.T) {
	if NormalizeNameKey("Héllo-World!") != "hélloworld" {
		t.Fatalf("name key=%q", NormalizeNameKey("Héllo-World!"))
	}
	if d := FuzzyNameDistance("SkillBranchExplore", "skill branch explore"); d == nil || *d != 0 {
		t.Fatalf("归一相等应 0=%v", d)
	}
	longA := "abcdefghij"
	longB := "abcdefghix"
	if d := FuzzyNameDistance(longA, longB); d == nil || *d != 1 {
		t.Fatalf("长名距离 1=%v", d)
	}
	if d := FuzzyNameDistance("short", "shord"); d != nil {
		t.Fatalf("短名（<8）距离应为 0 容差=%v", d)
	}
	if d := FuzzyNameDistance("", "x"); d != nil {
		t.Fatal("空名应返回 nil")
	}
	if d := FuzzyNameDistance("abc", "xyz"); d != nil {
		t.Fatal("超限应返回 nil")
	}
}

// TestStageTimer_计时与日志 阶段记录与汇总不 panic 且数值合理
func TestStageTimer_计时与日志(t *testing.T) {
	timer := NewStageTimer(" test ")
	if timer.scope != "test" {
		t.Fatalf("scope strip=%q", timer.scope)
	}
	timer.RunPhase("", func() {}) // 空名回退 phase
	timer.RunPhase("load", func() {})
	timer.Finish()
	if len(timer.phases) != 2 {
		t.Fatalf("阶段数=%d", len(timer.phases))
	}
	if timer.phases[0].name != "phase" || timer.phases[1].name != "load" {
		t.Fatalf("阶段名=%v", timer.phases)
	}
	if NewStageTimer("").scope != "unknown" {
		t.Fatal("空 scope 回退 unknown")
	}
}

// TestRichCompat_NoOp 全部空壳调用不 panic（对齐 D-16-1-c 恒 no-op 分支）
func TestRichCompat_NoOp(t *testing.T) {
	var console RichConsole
	console.Print("anything", 1)
	panel := Fit("body")
	if panel.Renderable != "body" {
		t.Fatal("Panel.fit 应包裹渲染对象")
	}
	progress := &RichProgress{}
	id1 := progress.AddTask()
	id2 := progress.AddTask()
	if id2 != id1+1 {
		t.Fatal("任务 ID 应递增")
	}
	progress.Update()
	tree := NewRichTree("root")
	child := tree.Add("leaf")
	if len(tree.Children) != 1 || child.Label != "leaf" {
		t.Fatal("树结构应保留")
	}
	_ = RichSpinnerColumn{}
	_ = RichTextColumn{}
	_ = RichBarColumn{}
	_ = RichTaskProgressColumn{}
}

// TestNormalizeEndpoint_归一化 对齐 _normalize_endpoint：默认端口/大小写/尾斜杠/query 排序
func TestNormalizeEndpoint_归一化(t *testing.T) {
	if NormalizeEndpoint("https://API.example.com:443/a/") != "https://api.example.com/a" {
		t.Fatalf("默认端口=%q", NormalizeEndpoint("https://API.example.com:443/a/"))
	}
	if NormalizeEndpoint("http://example.com:80/x/") != "http://example.com/x" {
		t.Fatalf("http 默认端口=%q", NormalizeEndpoint("http://example.com:80/x/"))
	}
	if NormalizeEndpoint("http://example.com:8080/x") != "http://example.com:8080/x" {
		t.Fatal("非默认端口应保留")
	}
	// query 键序排序
	a := NormalizeEndpoint("http://e.com/?b=2&a=1")
	b := NormalizeEndpoint("http://e.com/?a=1&b=2")
	if a != b {
		t.Fatalf("query 排序不一致: %q vs %q", a, b)
	}
	// 非 URL 输入仅去尾斜杠
	if NormalizeEndpoint("not a url/") != "not a url" {
		t.Fatalf("非 URL=%q", NormalizeEndpoint("not a url/"))
	}
}

// TestFirstEnv_顺序解析 对齐 _first_env
func TestFirstEnv_顺序解析(t *testing.T) {
	t.Setenv("TEST_ENV_A", "")
	t.Setenv("TEST_ENV_B", "b")
	if got := FirstEnv("TEST_ENV_A", "TEST_ENV_B", "TEST_ENV_C"); got != "b" {
		t.Fatalf("FirstEnv=%q", got)
	}
	if got := FirstEnv("TEST_ENV_C"); got != "" {
		t.Fatalf("缺失应空串=%q", got)
	}
}

// TestResolveUseSSLAndAddressing 对齐 use_ssl/addressing 三分支
func TestResolveUseSSLAndAddressing(t *testing.T) {
	t.Setenv("MARKET_S3_USE_SSL", "false")
	if resolveUseSSL("https://e.com") {
		t.Fatal("显式 false 应为 false")
	}
	t.Setenv("MARKET_S3_USE_SSL", "")
	if !resolveUseSSL("https://e.com") || resolveUseSSL("http://e.com") {
		t.Fatal("兜底应按 endpoint 前缀")
	}
	t.Setenv("MARKET_S3_ADDRESSING_STYLE", "path")
	if resolveAddressingStyle() != "path" {
		t.Fatal("path 解析")
	}
	t.Setenv("MARKET_S3_ADDRESSING_STYLE", "bogus")
	if resolveAddressingStyle() != "virtual" {
		t.Fatal("非法值回退 virtual")
	}
	t.Setenv("MARKET_S3_PAYLOAD_SIGNING_ENABLED", "true")
	if !resolvePayloadSigning() {
		t.Fatal("签名开关解析")
	}
}

// TestSortedKeys_排序助手
func TestSortedKeys_排序助手(t *testing.T) {
	keys := sortedKeys(map[string]string{"b": "1", "a": "2"})
	if !reflect.DeepEqual(keys, []string{"a", "b"}) {
		t.Fatalf("排序=%v", keys)
	}
}

// TestCanonicalJSON_分支 对齐 canonicalJSON 各类型分支
func TestCanonicalJSON_分支(t *testing.T) {
	value := []any{"s", 42, 1.5, true, nil, []any{1}, map[string]any{"k": "v"}}
	// 键序排序与类型混合往返（哈希确定性）
	if StableMetadataSHA256(value) == StableMetadataSHA256([]any{nil}) {
		t.Fatal("不同值哈希应不同")
	}
	// bool 与 nil 分支
	if StableMetadataSHA256(true) == StableMetadataSHA256(false) {
		t.Fatal("bool 哈希应区分")
	}
	// 不可序列化兜底（struct → str() 语义）
	type opaque struct{ A int }
	if StableMetadataSHA256(opaque{A: 1}) == "" {
		t.Fatal("兜底分支应产出非空哈希")
	}
}

// TestS3IO_错误路径 离线网络失败路径：URI 校验先行，网络错误统一向上传播
func TestS3IO_错误路径(t *testing.T) {
	if _, err := ReadS3Bytes(t.Context(), "http://not-s3/x"); err == nil {
		t.Fatal("非 S3 URI 应报错")
	}
	if _, err := ReadS3Text(t.Context(), "s3:///"); err == nil {
		t.Fatal("非法 URI 应报错")
	}
	if err := UploadS3Bytes(t.Context(), "http://x", []byte("p")); err == nil {
		t.Fatal("非 S3 URI 上传应报错")
	}
	if _, err := DownloadS3ObjectToPath(t.Context(), "http://x", "/tmp/symphony-16.1-test/obj"); err == nil {
		t.Fatal("非 S3 URI 下载应报错")
	}
	// 真实 S3 URI：离线环境网络失败（错误统一向上传播，不吞）
	if _, err := ReadS3Text(t.Context(), "s3://nonexistent-bucket-for-test/key"); err == nil {
		t.Fatal("网络失败应报错（不吞）")
	}
}

// TestCreateS3Client_构造 离线构造客户端（不发起网络）
func TestCreateS3Client_构造(t *testing.T) {
	t.Setenv("MARKET_S3_ENDPOINT", "https://s3.test.local")
	t.Setenv("MARKET_S3_ACCESS_KEY", "ak")
	t.Setenv("MARKET_S3_SECRET_KEY", "sk")
	t.Setenv("MARKET_S3_REGION", "us-west-2")
	client, err := CreateS3Client(t.Context(), nil, "path")
	if err != nil || client == nil {
		t.Fatalf("构造失败: %v", err)
	}
	t.Setenv("MARKET_S3_ENDPOINT", "http://s3.test.local")
	client2, err := CreateS3Client(t.Context(), nil, "")
	if err != nil || client2 == nil {
		t.Fatalf("http 构造失败: %v", err)
	}
}

// TestS3ErrorClassify_错误分类 对齐 _is_retryable_put_error/_is_missing_object_error
func TestS3ErrorClassify_错误分类(t *testing.T) {
	if !IsRetryablePutError(errors.New("upstream: XAmzContentSHA256Mismatch detected")) {
		t.Fatal("文本命中应可重试")
	}
	if !IsRetryablePutError(errors.New("VirtualHostDomainRequired")) {
		t.Fatal("第二码应可重试")
	}
	if IsRetryablePutError(errors.New("access denied")) {
		t.Fatal("其他错误不可重试")
	}
	if !IsMissingObjectError(errors.New("NoSuchKey")) {
		t.Fatal("NoSuchKey 应判定缺失")
	}
	if !IsMissingObjectError(errors.New("404 Not Found")) {
		t.Fatal("404 应判定缺失")
	}
	if IsMissingObjectError(errors.New("boom")) {
		t.Fatal("其他错误不判缺失")
	}
}

// TestMaterializeS3Dir_错误路径 非法 base URI 与离线网络失败统一报错
func TestMaterializeS3Dir_错误路径(t *testing.T) {
	if _, err := MaterializeS3Dir(t.Context(), "http://not-s3", nil, ""); err == nil {
		t.Fatal("非法 base 应报错")
	}
	if _, err := MaterializeS3Dir(t.Context(), "s3://nonexistent-bucket-for-test/", nil, ""); err == nil {
		t.Fatal("离线网络失败应报错（不吞）")
	}
}

// TestDownloadRelative_错误传播 非缺失错误应向上传播
func TestDownloadRelative_错误传播(t *testing.T) {
	ok, err := DownloadS3RelativeObjectIfExists(t.Context(), "http://x", "a", "/tmp/symphony-16.1-test/rel")
	if ok || err == nil {
		t.Fatalf("非 S3 base 应报错: ok=%v err=%v", ok, err)
	}
}
