package mcp

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/common"
)

// commonRegister 注册能力域实现到 common 注入点（分层规则 R1）。
func commonRegister(domain string, impl any) {
	common.Register(domain, impl)
}

// 本文件对齐 Python credential.py 的自定义 MCP 子集：
// 占位符检测、AES-256-GCM 凭证存储、resolve_placeholders。
// 包清单依赖符号（load_token_schema/required_tokens_from_schema/
// build_credentials_prompt 的 schema 分支/detect_credential_kind）随 Hub/包生态
// 不迁（spec 偏差 b-skip-1/b-reg-1）；host_oauth 分支不迁（b-cred-1）。

// ──────────────────────────── 常量 ────────────────────────────

const (
	// credFormatVersion 加密信封版本（Python _CRED_FORMAT_VERSION）。
	credFormatVersion = 1
	// keyInfo HKDF info（Python _KEY_INFO）。
	keyInfo = "jiuwenswarm-mcp-credential-v1"
	// fallbackMachineID 机器标识兜底常量（Python _FALLBACK_MACHINE_ID）。
	fallbackMachineID = "unknown-machine-id"
	// fallbackUserSID 用户标识兜底常量（Python _FALLBACK_USER_SID）。
	fallbackUserSID = "unknown-user-sid"
)

// 凭证策略种类（Python KIND_* 常量）。
const (
	KindNone     = "none"
	KindToken    = "token"
	KindCliOAuth = "cli_oauth"
	KindOAuth    = "oauth"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// placeholderRe ${VAR} 占位符正则（Python _PLACEHOLDER_RE）。
var placeholderRe = regexp.MustCompile(`\$\{(\w+)\}`)

// ──────────────────────────── 结构体 ────────────────────────────

// CredentialStore 按 MCP 一文件的加密 token 存储。
// 布局：<workspace>/mcp/credentials/<name>.json，内容为加密信封
// {v,salt,nonce,ct}。每 MCP 一文件使删除简单、并发互不覆盖。
// Python: CredentialStore（credential.py:336-429）。
type CredentialStore struct {
	root string
	// needsReencrypt 明文旧文件名单，下次 _save 惰性重加密。
	needsReencrypt map[string]bool
	mu             sync.Mutex
}

// NewCredentialStore 构造并确保 credentials 目录存在。
// Python: __init__（:344-350）。
func NewCredentialStore(workspaceDir string) *CredentialStore {
	root := filepath.Join(workspaceDir, "mcp", "credentials")
	if err := os.MkdirAll(root, 0o755); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", root).
			Msg("[mcp.credential] failed to ensure credentials dir")
	}
	return &CredentialStore{root: root, needsReencrypt: map[string]bool{}}
}

// ──────────────────────────── 导出函数 ────────────────────────────

// ExtractPlaceholders 收集 server cfg 的 env/headers/staticEnv/url/args 里全部
// ${VAR} 占位符名。供连接链判定 token 缺失项。
// Python: extract_placeholders（:202-226）。
func ExtractPlaceholders(mcpCfg map[string]any) []string {
	found := map[string]bool{}
	if mcpCfg == nil {
		return []string{}
	}
	for _, key := range []string{"env", "headers", "staticEnv"} {
		if val, ok := mcpCfg[key].(map[string]any); ok {
			for _, v := range val {
				if s, ok := v.(string); ok {
					collectPlaceholders(s, found)
				}
			}
		}
	}
	if url, ok := mcpCfg["url"].(string); ok {
		collectPlaceholders(url, found)
	}
	if args, ok := mcpCfg["args"].([]any); ok {
		for _, a := range args {
			if s, ok := a.(string); ok {
				collectPlaceholders(s, found)
			}
		}
	}
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	// 稳定顺序（Python set 无序，Go 侧排序便于测试与日志确定性）
	sortStrings(out)
	return out
}

// ResolvePlaceholders 返回 entry 的副本，全部 ${VAR} 按存储替换。
// 缺失 token 保留占位符字面量，调用方据此判定未配置。
// Python: resolve_placeholders（:456-465）。
func ResolvePlaceholders(entry map[string]any, store *CredentialStore, name string) map[string]any {
	n := name
	if n == "" {
		if s, ok := entry["name"].(string); ok {
			n = strings.TrimSpace(s)
		}
	}
	var tokens map[string]string
	if n != "" {
		tokens = store.GetAll(n)
	}
	out, _ := resolveNode(entry, tokens).(map[string]any)
	return out
}

// EncryptPayload 明文 dict 加密为磁盘信封 {v,salt,nonce,ct}（全 base64）。
// Python: _encrypt_payload（:136-151）。
func EncryptPayload(data map[string]string) map[string]string {
	salt := randomBytes(16)
	nonce := randomBytes(12)
	key := deriveKey(salt)
	plaintext, _ := json.Marshal(data)
	ct := aeadSeal(key, nonce, plaintext, salt)
	return map[string]string{
		"v":     "1", // strconv.Itoa(credFormatVersion)
		"salt":  base64.StdEncoding.EncodeToString(salt),
		"nonce": base64.StdEncoding.EncodeToString(nonce),
		"ct":    base64.StdEncoding.EncodeToString(ct),
	}
}

// DecryptPayload 信封解回凭证 dict。任何失败（损坏/密钥轮换）返回空 dict——
// 对齐"文件不可读 → 空"契约，密钥丢失只需重填 token。
// Python: _decrypt_payload（:154-169）。
func DecryptPayload(blob map[string]any) map[string]string {
	defer func() { _ = recover() }() // 任意解密失败 → 空（Python except Exception）
	salt, err := base64.StdEncoding.DecodeString(strOfAny(blob["salt"]))
	if err != nil || len(salt) == 0 {
		return map[string]string{}
	}
	nonce, err := base64.StdEncoding.DecodeString(strOfAny(blob["nonce"]))
	if err != nil || len(nonce) == 0 {
		return map[string]string{}
	}
	ct, err := base64.StdEncoding.DecodeString(strOfAny(blob["ct"]))
	if err != nil || len(ct) == 0 {
		return map[string]string{}
	}
	key := deriveKey(salt)
	plaintext, err := aeadOpen(key, nonce, ct, salt)
	if err != nil {
		return map[string]string{}
	}
	var data map[string]string
	if err := json.Unmarshal(plaintext, &data); err != nil {
		return map[string]string{}
	}
	return data
}

// GetMachineID 稳定机器标识（Linux /etc/machine-id、boot_id；macOS IOPlatformUUID；
// Windows MachineGuid）。缺失回落常量，永不报错。
// Python: _get_machine_id（:70-102）。
func GetMachineID() string {
	if runtime.GOOS == "windows" {
		if mid := readWindowsMachineGuid(); mid != "" {
			return mid
		}
		return fallbackMachineID
	}
	if runtime.GOOS == "darwin" {
		out := runCapture("/usr/sbin/ioreg", "-d2", "-c", "IOPlatformExpertDevice")
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "IOPlatformUUID") {
				parts := strings.Split(line, `"`)
				if len(parts) >= 4 && parts[3] != "" {
					return parts[3]
				}
			}
		}
		return fallbackMachineID
	}
	for _, p := range []string{"/etc/machine-id", "/proc/sys/kernel/random/boot_id"} {
		raw, err := os.ReadFile(p)
		if err == nil {
			if mid := strings.TrimSpace(string(raw)); mid != "" {
				return mid
			}
		}
	}
	return fallbackMachineID
}

// RegisterCredentialToCommon 注册 mcp_credential 能力域（幂等）。
// 消费方（common/mcp_config.go build_mcp_credential_resolver）经
// common.Provider("mcp_credential") 断言 GetAll 方法集（见 mcp_config_test.go
// fakeCredentialStore 形状）。
// Python: _register_common_provider（:487-497）。
func RegisterCredentialToCommon(store *CredentialStore) {
	commonRegister("mcp_credential", store)
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// collectPlaceholders 正则收集占位符名。
func collectPlaceholders(s string, found map[string]bool) {
	for _, m := range placeholderRe.FindAllStringSubmatch(s, -1) {
		found[m[1]] = true
	}
}

// sortStrings 原地排序（避专用包导入）。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// randomBytes os.urandom 等价。
func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // 系统熵源失败属不可恢复
	}
	return b
}

// deriveKey HKDF-SHA256 由机器+用户身份与每文件 salt 派生 256 位密钥；
// salt 兼作 AEAD 关联数据，异文件换 salt 即解密失败。
// Python: _derive_key（:123-133）。
func deriveKey(salt []byte) []byte {
	ikm := []byte(GetMachineID() + "|" + getUserSID())
	out := make([]byte, 32)
	k := hkdf.New(sha256.New, ikm, salt, []byte(keyInfo))
	if _, err := k.Read(out); err != nil {
		panic(err) // HKDF 固定参数下不可失败
	}
	return out
}

// getUserSID 跨用户隔离标识（Windows DOMAIN\USER，Unix uid:user）。
// 缺失回落常量，永不报错。Python: _get_user_sid（:105-120）。
func getUserSID() string {
	if runtime.GOOS == "windows" {
		domain := os.Getenv("USERDOMAIN")
		user := os.Getenv("USERNAME")
		if user != "" {
			if domain != "" {
				return domain + "\\" + user
			}
			return user
		}
		return fallbackUserSID
	}
	uid := os.Getuid()
	user := os.Getenv("USER")
	if uid != 0 || user != "" {
		return itoa(uid) + ":" + user
	}
	return fallbackUserSID
}

// itoa 避 fmt 导入的整数字符串化。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// aeadSeal AES-256-GCM 加密。
func aeadSeal(key, nonce, plaintext, aad []byte) []byte {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm.Seal(nil, nonce, plaintext, aad)
}

// aeadOpen AES-256-GCM 解密。
func aeadOpen(key, nonce, ct, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ct, aad)
}

// runCapture 捕获外部命令 stdout（macOS ioreg 用，2s 超时对齐 Python）。
// Python: subprocess.run(..., capture_output=True, timeout=2)（:80-87）。
func runCapture(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// path 单 MCP 凭证文件路径。Python: _path（:352-353）。
func (s *CredentialStore) path(name string) string {
	return filepath.Join(s.root, strings.TrimSpace(name)+".json")
}

// loadCred 读并解密单文件。明文旧文件标记惰性重加密。
// Python: _load（:355-373）。
func (s *CredentialStore) loadCred(name string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadCredLocked(name)
}

// loadCredLocked 无锁读（saveToken 等已在锁内的调用方复用）。
func (s *CredentialStore) loadCredLocked(name string) map[string]string {
	p := s.path(name)
	raw, err := os.ReadFile(p)
	if err != nil {
		return map[string]string{}
	}
	text := strings.TrimPrefix(string(raw), "\ufeff") // utf-8-sig 容忍 BOM
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return map[string]string{}
	}
	if data == nil {
		return map[string]string{}
	}
	if _, hasV := data["v"]; hasV {
		if _, hasCt := data["ct"]; hasCt {
			return DecryptPayload(data)
		}
	}
	// 明文旧文件——下次 _save 重加密。
	s.needsReencrypt[name] = true
	out := map[string]string{}
	for k, v := range data {
		if str, ok := v.(string); ok {
			out[k] = str
		}
	}
	return out
}

// saveCred 原子写加密信封 + Unix 权限收紧到 0600。
// tempfile + rename 保证原子性（要么完整新值，要么保留旧值）；失败清理残留临时文件。
// Python: _save（:375-410）。
func (s *CredentialStore) saveCred(name string, data map[string]string) {
	p := s.path(name)
	delete(s.needsReencrypt, name)
	blob, _ := json.Marshal(EncryptPayload(data))
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", p).
			Msg("[mcp.credential] failed to write")
		return
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		logger.Debug(logComponent).Err(err).Str("path", tmp).
			Msg("[mcp.credential] chmod 0600 failed")
	}
	if err := os.Rename(tmp, p); err != nil {
		logger.Warn(logComponent).Err(err).Str("path", p).
			Msg("[mcp.credential] failed to write")
		_ = os.Remove(tmp) // 失败时清理残留临时文件
	}
}

// SaveToken 写单个 token。Python: save_token（:412-415）。
func (s *CredentialStore) SaveToken(name, key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.loadCredLocked(name)
	data[strings.TrimSpace(key)] = value
	s.saveCred(name, data)
}

// GetToken 读单个 token，缺失返回 nil。Python: get_token（:417-418）。
func (s *CredentialStore) GetToken(name, key string) *string {
	data := s.loadCred(name)
	if v, ok := data[strings.TrimSpace(key)]; ok {
		return &v
	}
	return nil
}

// GetAll 读全部 token（明文 dict）。Python: get_all（:420-421）。
func (s *CredentialStore) GetAll(name string) map[string]string {
	return s.loadCred(name)
}

// DeleteMcp 删除单 MCP 凭证文件。Python: delete_mcp（:423-429）。
func (s *CredentialStore) DeleteMcp(name string) {
	p := s.path(name)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Warn(logComponent).Err(err).Str("path", p).
			Msg("[mcp.credential] failed to delete")
	}
}

// resolveNode 递归替换 str/dict/list 节点中的占位符。
// Python: _resolve_node（:446-453）。
func resolveNode(node any, tokens map[string]string) any {
	switch v := node.(type) {
	case string:
		return substitute(v, tokens)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, vv := range v {
			out[k] = resolveNode(vv, tokens)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, vv := range v {
			out[i] = resolveNode(vv, tokens)
		}
		return out
	default:
		return node
	}
}

// substitute 占位符替换，缺失保留字面量。Python: _substitute（:439-443）。
func substitute(value string, tokens map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(value, func(m string) string {
		sub := placeholderRe.FindStringSubmatch(m)
		if v, ok := tokens[sub[1]]; ok {
			return v
		}
		return m
	})
}
