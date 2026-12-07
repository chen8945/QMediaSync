package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"qmediasync/internal/helpers"
)

const (
	// ChecksumsAssetName 是 release 流水线发布的 sha256sum 格式校验文件名。
	ChecksumsAssetName = "checksums.txt"
	// ChecksumsSignatureAssetName 是 release 流水线对 checksums.txt 生成的 Ed25519 签名文件名。
	ChecksumsSignatureAssetName = "checksums.txt.sig"

	defaultUpdaterUserAgent    = "QMediaSync-updater"
	officialReleaseURLPrefix   = "/chen8945/QMediaSync/releases/"
	maxChecksumsFileBytes      = 1 << 20 // 1 MiB
	maxChecksumsSignatureBytes = 4 << 10 // 4 KiB
)

// ReleaseSigningPublicKeyHex 编译期通过 -ldflags 注入的 Ed25519 发布签名公钥（Hex 编码，32 字节）。
// 为空表示当前是未嵌入发布公钥的本地开发或测试构建。
var ReleaseSigningPublicKeyHex = ""

func hasReleasePathTraversal(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == "." || segment == ".." || strings.EqualFold(segment, "%2e%2e") {
			return true
		}
		if decoded, err := url.PathUnescape(segment); err == nil {
			if decoded == "." || decoded == ".." || strings.Contains(decoded, "/..") || strings.Contains(decoded, "../") || strings.Contains(decoded, "\\") {
				return true
			}
		}
	}
	return false
}

// ValidateOfficialReleaseURL 严格校验资源地址属于官方仓库 QMediaSync 的 GitHub Releases 路径。
func ValidateOfficialReleaseURL(rawURL string) error {
	if rawURL == "" {
		return errors.New("发布资源下载地址不能为空")
	}
	if strings.ContainsAny(rawURL, " \t\r\n\\#") {
		return errors.New("发布资源下载地址包含非法字符")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("解析发布资源下载地址失败：%w", err)
	}
	if parsed.Opaque != "" || parsed.User != nil {
		return errors.New("发布资源下载地址不能包含凭据")
	}
	if parsed.Scheme != "https" {
		return errors.New("发布资源下载地址必须使用 https")
	}
	if !strings.EqualFold(parsed.Host, "github.com") {
		return fmt.Errorf("发布资源主机 %q 不在官方允许列表中", parsed.Host)
	}
	if hasReleasePathTraversal(parsed.Path) || hasReleasePathTraversal(parsed.EscapedPath()) {
		return errors.New("发布资源下载地址不能包含路径穿越")
	}
	if !strings.HasPrefix(parsed.Path, officialReleaseURLPrefix) || len(parsed.Path) <= len(officialReleaseURLPrefix) {
		return fmt.Errorf("发布资源路径 %q 不在官方仓库发布目录内", parsed.Path)
	}
	name := path.Base(parsed.Path)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return errors.New("发布资源文件名无效")
	}
	return nil
}

// OfficialAssetFileName 校验官方发布 URL 并提取安全的资产文件名。
func OfficialAssetFileName(rawURL string) (string, error) {
	if err := ValidateOfficialReleaseURL(rawURL); err != nil {
		return "", err
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	name := path.Base(parsed.Path)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", errors.New("发布资源文件名无效")
	}
	return name, nil
}

func decodeEd25519Signature(sigData []byte) ([]byte, error) {
	if len(sigData) == ed25519.SignatureSize {
		sig := make([]byte, ed25519.SignatureSize)
		copy(sig, sigData)
		return sig, nil
	}
	trimmed := strings.TrimSpace(string(sigData))
	if trimmed == "" {
		return nil, errors.New("签名内容为空")
	}
	if len(trimmed) == ed25519.SignatureSize*2 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == ed25519.SignatureSize {
			return decoded, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if decoded, err := enc.DecodeString(trimmed); err == nil && len(decoded) == ed25519.SignatureSize {
			return decoded, nil
		}
	}
	return nil, errors.New("签名格式无效，期望 64 字节二进制、Hex 或 Base64 Ed25519 签名")
}

// VerifyChecksumSignature 使用十六进制编码的 Ed25519 公钥校验 checksums.txt 签名。
// 支持 64 字节原始二进制、Base64 或 Hex 编码的签名。
func VerifyChecksumSignature(checksumsData, sigData []byte, pubKeyHex string) error {
	pubHex := strings.TrimSpace(pubKeyHex)
	if pubHex == "" {
		return errors.New("发布签名公钥未配置")
	}
	pubKeyBytes, err := hex.DecodeString(pubHex)
	if err != nil || len(pubKeyBytes) != ed25519.PublicKeySize {
		return errors.New("发布签名公钥格式无效")
	}
	sig, err := decodeEd25519Signature(sigData)
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(pubKeyBytes), checksumsData, sig) {
		return errors.New("校验文件 Ed25519 签名验证失败")
	}
	return nil
}

// VerifyPackageSHA256 根据 checksums.txt 内容校验本地更新包文件的 SHA-256 摘要。
func VerifyPackageSHA256(checksumsData []byte, packagePath string) error {
	name := filepath.Base(packagePath)
	var expected string
	for line := range strings.SplitSeq(string(checksumsData), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("校验文件中未找到 %s", name)
	}
	if decoded, err := hex.DecodeString(expected); err != nil || len(decoded) != sha256.Size {
		return fmt.Errorf("校验文件中的 SHA-256 格式无效：%s", name)
	}
	f, err := os.Open(packagePath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if actual := hex.EncodeToString(h.Sum(nil)); actual != expected {
		return fmt.Errorf("更新包 sha256 不匹配，期望 %s，实际 %s", expected, actual)
	}
	return nil
}

const verificationAssetFetchTimeout = 60 * time.Second

func fetchBoundedVerificationAsset(ctx context.Context, httpProxy, assetURL, userAgent string, maxBytes int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	transport, err := helpers.GetProxyTransport(httpProxy)
	if err != nil {
		return nil, fmt.Errorf("初始化代理传输失败：%w", err)
	}
	defer transport.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败：%w", err)
	}
	req.Header.Set("User-Agent", userAgent)

	client := &http.Client{
		Transport: transport,
		Timeout:   verificationAssetFetchTimeout,
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP 状态码：%d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("校验文件大小超出限制（%d > %d）", resp.ContentLength, maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("校验文件大小超出限制（超过 %d 字节）", maxBytes)
	}
	return data, nil
}

// VerifyUpdatePackage 校验下载更新包的签名与 SHA-256。
// 当嵌入了 ReleaseSigningPublicKeyHex 时强制要求 checksums.txt 与 checksums.txt.sig 均存在且验签通过；
// 未嵌入公钥时记录告警并继续校验 SHA-256（requireChecksum 为 true 时仍要求 checksums.txt）。
func VerifyUpdatePackage(ctx context.Context, httpProxy, checksumURL, checksumSigURL, packagePath, userAgent string, requireChecksum bool) error {
	if userAgent == "" {
		userAgent = defaultUpdaterUserAgent
	}
	pubKeyHex := strings.TrimSpace(ReleaseSigningPublicKeyHex)
	if pubKeyHex != "" {
		if checksumURL == "" {
			return fmt.Errorf("该版本未发布 %s，无法校验更新包", ChecksumsAssetName)
		}
		if checksumSigURL == "" {
			return fmt.Errorf("该版本未发布 %s，无法校验发布签名", ChecksumsSignatureAssetName)
		}
		checksumsData, err := fetchBoundedVerificationAsset(ctx, httpProxy, checksumURL, userAgent, maxChecksumsFileBytes)
		if err != nil {
			return fmt.Errorf("下载校验文件失败：%w", err)
		}
		sigData, err := fetchBoundedVerificationAsset(ctx, httpProxy, checksumSigURL, userAgent, maxChecksumsSignatureBytes)
		if err != nil {
			return fmt.Errorf("下载签名文件失败：%w", err)
		}
		if err := VerifyChecksumSignature(checksumsData, sigData, pubKeyHex); err != nil {
			return err
		}
		return VerifyPackageSHA256(checksumsData, packagePath)
	}

	helpers.AppLogger.Warnf("当前构建未嵌入发布签名公钥，跳过 %s 签名验证（仅校验 SHA-256）", ChecksumsSignatureAssetName)
	if checksumURL == "" {
		if requireChecksum {
			return fmt.Errorf("该版本未发布 %s，无法校验更新包", ChecksumsAssetName)
		}
		helpers.AppLogger.Warnf("该版本未发布 %s，跳过更新包校验", ChecksumsAssetName)
		return nil
	}
	checksumsData, err := fetchBoundedVerificationAsset(ctx, httpProxy, checksumURL, userAgent, maxChecksumsFileBytes)
	if err != nil {
		return fmt.Errorf("下载校验文件失败：%w", err)
	}
	return VerifyPackageSHA256(checksumsData, packagePath)
}
