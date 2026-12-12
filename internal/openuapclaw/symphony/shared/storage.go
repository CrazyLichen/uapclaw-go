package shared

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
)

// ──────────────────────────── 常量 ────────────────────────────

// supportedSchemes 支持的 S3 协议（对齐 storage.py:19 _SUPPORTED_SCHEMES）
var supportedSchemes = map[string]bool{"s3": true, "obs": true}

// defaultDownloadNames 默认下载名单（对齐 storage.py:21 _DEFAULT_DOWNLOAD_NAMES）
var defaultDownloadNames = []string{"manifest.json", "tree_index.yaml", "catalog.jsonl", "tree_index.html"}

// ──────────────────────────── 结构体 ────────────────────────────

// S3Location S3 对象定位（对齐 storage.py:23 S3Location，frozen dataclass）
type S3Location struct {
	// Scheme 协议（s3|obs）
	Scheme string
	// Bucket 桶名
	Bucket string
	// Key 对象键
	Key string
}

// URI 组装对象 URI（对齐 storage.py:28 uri property）
func (l S3Location) URI() string {
	if l.Key != "" {
		return fmt.Sprintf("%s://%s/%s", l.Scheme, l.Bucket, l.Key)
	}
	return fmt.Sprintf("%s://%s", l.Scheme, l.Bucket)
}

// ──────────────────────────── 导出函数 ────────────────────────────

// IsS3URI 判断字符串是否为受支持的 S3/OBS URI（对齐 storage.py:37 is_s3_uri）
func IsS3URI(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	return supportedSchemes[strings.ToLower(parsed.Scheme)]
}

// ParseS3URI 解析 S3 URI。
// 对齐 storage.py:43 parse_s3_uri：scheme/bucket/key 校验；require_key 时 key 非空。
func ParseS3URI(uri string, requireKey bool) (S3Location, error) {
	parsed, err := url.Parse(strings.TrimSpace(uri))
	if err != nil {
		return S3Location{}, fmt.Errorf("Invalid S3 URI: %s", uri)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	bucket := strings.TrimSpace(parsed.Host)
	key := strings.Trim(strings.TrimPrefix(parsed.Path, "/"), "/")
	if !supportedSchemes[scheme] || bucket == "" {
		return S3Location{}, fmt.Errorf("Invalid S3 URI: %s", uri)
	}
	if requireKey && key == "" {
		return S3Location{}, fmt.Errorf("Invalid S3 URI: %s", uri)
	}
	return S3Location{Scheme: scheme, Bucket: bucket, Key: key}, nil
}

// JoinS3URI 在基础 URI 上拼接相对路径段。
// 对齐 storage.py:52 join_s3_uri：各段去斜杠拼接；base 无 key 时直接用 suffix。
func JoinS3URI(baseURI string, parts ...string) (string, error) {
	location, err := ParseS3URI(baseURI, false)
	if err != nil {
		return "", err
	}
	suffixParts := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.Trim(strings.TrimSpace(part), "/")
		if trimmed != "" {
			suffixParts = append(suffixParts, trimmed)
		}
	}
	suffix := strings.Join(suffixParts, "/")
	key := strings.Trim(location.Key, "/")
	var finalKey string
	switch {
	case key != "" && suffix != "":
		finalKey = key + "/" + suffix
	case suffix != "":
		finalKey = suffix
	default:
		finalKey = key
	}
	return S3Location{Scheme: location.Scheme, Bucket: location.Bucket, Key: finalKey}.URI(), nil
}

// ReadS3Bytes 读取 S3 对象字节（对齐 storage.py:66 read_s3_bytes）
func ReadS3Bytes(ctx context.Context, uri string) ([]byte, error) {
	location, err := ParseS3URI(uri, true)
	if err != nil {
		return nil, err
	}
	client, err := CreateS3Client(ctx, nil, "")
	if err != nil {
		return nil, err
	}
	out, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: &location.Bucket, Key: &location.Key})
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(out.Body)
}

// ReadS3Text 读取 S3 对象文本（对齐 storage.py:80 read_s3_text，encoding 固定 utf-8）。
func ReadS3Text(ctx context.Context, uri string) (string, error) {
	data, err := ReadS3Bytes(ctx, uri)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// DownloadS3ObjectToPath 下载对象到本地路径（对齐 storage.py:84，父目录自动创建）
func DownloadS3ObjectToPath(ctx context.Context, uri, destinationPath string) (string, error) {
	parent := filepath.Dir(destinationPath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	data, err := ReadS3Bytes(ctx, uri)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(destinationPath, data, 0o644); err != nil {
		return "", err
	}
	return destinationPath, nil
}

// DownloadS3RelativeObjectIfExists 相对路径对象存在则下载，缺失返回 false。
// 对齐 storage.py:92 download_s3_relative_object_if_exists（缺失对象错误吞掉）。
func DownloadS3RelativeObjectIfExists(ctx context.Context, baseURI, relativePath, destinationPath string) (bool, error) {
	joined, err := JoinS3URI(baseURI, relativePath)
	if err != nil {
		return false, err
	}
	_, err = DownloadS3ObjectToPath(ctx, joined, destinationPath)
	if err == nil {
		return true, nil
	}
	if IsMissingObjectError(err) {
		return false, nil
	}
	return false, err
}

// UploadS3Bytes 上传字节到 S3（对齐 storage.py:101 upload_s3_bytes）
func UploadS3Bytes(ctx context.Context, uri string, payload []byte) error {
	location, err := ParseS3URI(uri, true)
	if err != nil {
		return err
	}
	client, err := CreateS3Client(ctx, nil, "")
	if err != nil {
		return err
	}
	_, err = client.PutObject(ctx, &s3.PutObjectInput{Bucket: &location.Bucket, Key: &location.Key, Body: strings.NewReader(string(payload))})
	return err
}

// MaterializeS3Dir 将远端目录物化到临时缓存目录。
// 对齐 storage.py:137 materialize_s3_dir：sha1 前 16 位缓存键 + manifest.json 前置 + 缺失即报错。
func MaterializeS3Dir(ctx context.Context, baseURI string, relativePaths []string, cacheNamespace string) (string, error) {
	normalizedBase := strings.TrimRight(baseURI, "/")
	if cacheNamespace == "" {
		cacheNamespace = "s3-dir-cache"
	}
	cacheRoot := filepath.Join(os.TempDir(), cacheNamespace)
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return "", err
	}
	sum := sha1.Sum([]byte(normalizedBase))
	cacheKey := hex.EncodeToString(sum[:])[:16]
	localDir := filepath.Join(cacheRoot, cacheKey)
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return "", err
	}
	names := relativePaths
	if len(names) == 0 {
		names = append([]string{}, defaultDownloadNames...)
	}
	hasManifest := false
	for _, name := range names {
		if name == "manifest.json" {
			hasManifest = true
		}
	}
	if !hasManifest {
		names = append([]string{"manifest.json"}, names...)
	}
	for _, relative := range names {
		if _, err := DownloadS3RelativeObjectIfExists(ctx, normalizedBase, relative, filepath.Join(localDir, relative)); err != nil {
			return "", err
		}
	}
	manifestPath := filepath.Join(localDir, "manifest.json")
	if _, err := os.Stat(manifestPath); err != nil {
		return "", fmt.Errorf("Index manifest not found under %s", normalizedBase)
	}
	return localDir, nil
}

// CreateS3Client 构造 S3 客户端。
// 对齐 storage.py:163 create_s3_client：MARKET_S3_/OBS_/AWS_ 三级环境变量解析 + us-east-1 兜底。
// 偏差 D-16-1-g：payload_signing_enabled/addressing_style 以 UsePathStyle 表达 addressing；
// payload 签名开关留缝（aws-sdk-go-v2 需中间件级注入，⤴️16.3 首消费批拍板）。
func CreateS3Client(ctx context.Context, payloadSigningEnabled *bool, addressingStyle string) (*s3.Client, error) {
	if addressingStyle == "" {
		addressingStyle = resolveAddressingStyle()
	}
	if payloadSigningEnabled == nil {
		resolved := resolvePayloadSigning()
		payloadSigningEnabled = &resolved
	}
	endpoint := FirstEnv("MARKET_S3_ENDPOINT", "OBS_ENDPOINT", "S3_ENDPOINT", "AWS_ENDPOINT_URL")
	accessKey := FirstEnv("MARKET_S3_ACCESS_KEY", "OBS_ACCESS_KEY", "AWS_ACCESS_KEY_ID")
	secretKey := FirstEnv("MARKET_S3_SECRET_KEY", "OBS_SECRET_KEY", "AWS_SECRET_ACCESS_KEY")
	region := FirstEnv("MARKET_S3_REGION", "OBS_REGION", "AWS_REGION", "AWS_DEFAULT_REGION")
	if region == "" {
		region = "us-east-1"
	}
	useSSL := resolveUseSSL(endpoint)

	opts := []func(*awscfg.LoadOptions) error{awscfg.WithRegion(region)}
	if accessKey != "" && secretKey != "" {
		opts = append(opts, awscfg.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")))
	}
	cfg, err := awscfg.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	clientOpts := []func(*s3.Options){func(o *s3.Options) { o.UsePathStyle = addressingStyle == "path" }}
	// D-16-1-g 回收（16.3）：payload 签名开关关闭时注入 unsigned-payload 中间件
	// （等价 Python create_s3_client 的 payload_signing_enabled=False 语义）。
	if !*payloadSigningEnabled {
		clientOpts = append(clientOpts, func(o *s3.Options) {
			o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
				return v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware(stack)
			})
		})
	}
	if endpoint != "" {
		clientOpts = append(clientOpts, func(o *s3.Options) { o.BaseEndpoint = &endpoint })
	}
	// useSSL=false 时以 http:// 前缀表达
	if !useSSL && endpoint != "" && strings.HasPrefix(endpoint, "https://") {
		httpEndpoint := "http://" + strings.TrimPrefix(endpoint, "https://")
		clientOpts = append(clientOpts, func(o *s3.Options) { o.BaseEndpoint = &httpEndpoint })
	}
	return s3.NewFromConfig(cfg, clientOpts...), nil
}

// FirstEnv 依次取首个非空环境变量（对齐 _first_env）
func FirstEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}

// IsRetryablePutError 判断上传是否可重试（对齐 _is_retryable_put_error）
func IsRetryablePutError(err error) bool {
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		code := strings.TrimSpace(apiErr.ErrorCode())
		if code == "XAmzContentSHA256Mismatch" || code == "VirtualHostDomainRequired" {
			return true
		}
	}
	text := err.Error()
	return strings.Contains(text, "XAmzContentSHA256Mismatch") || strings.Contains(text, "VirtualHostDomainRequired")
}

// IsMissingObjectError 判断对象缺失错误（对齐 _is_missing_object_error）
func IsMissingObjectError(err error) bool {
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		code := strings.TrimSpace(apiErr.ErrorCode())
		if code == "NoSuchKey" || code == "404" || code == "NotFound" {
			return true
		}
	}
	text := err.Error()
	return strings.Contains(text, "NoSuchKey") || strings.Contains(text, "Not Found") || strings.Contains(text, "404")
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// resolveUseSSL SSL 开关解析（对齐 create_s3_client 的 use_ssl 分支：显式值 → endpoint 前缀兜底）
func resolveUseSSL(endpoint string) bool {
	raw := strings.ToLower(FirstEnv("MARKET_S3_USE_SSL"))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		if endpoint != "" {
			return strings.HasPrefix(endpoint, "https://")
		}
		return true
	}
}

// resolveAddressingStyle 寻址风格解析（对齐 _resolve_addressing_style_from_env）
func resolveAddressingStyle() string {
	raw := strings.ToLower(strings.TrimSpace(FirstEnv("MARKET_S3_ADDRESSING_STYLE", "OBS_S3_ADDRESSING_STYLE")))
	if raw == "" {
		return "virtual"
	}
	if raw == "path" {
		return "path"
	}
	return "virtual"
}

// resolvePayloadSigning 签名开关解析（对齐 _resolve_payload_signing_enabled_from_env）
func resolvePayloadSigning() bool {
	raw := strings.ToLower(FirstEnv("MARKET_S3_PAYLOAD_SIGNING_ENABLED", "OBS_S3_PAYLOAD_SIGNING_ENABLED"))
	return raw == "1" || raw == "true" || raw == "yes" || raw == "on"
}

// sortedKeys 键序排序助手（保留供 canonical 化扩展）
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
