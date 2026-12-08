// release-sign 是供 CI 发布流水线与本地维护使用的 Ed25519 发布签名辅助工具，
// 不属于 QMediaSync 产品主程序入口（产品入口位于 backend/main.go）。
//
// 工具提供 derive-pubkey 与 sign 两个子命令，统一从环境变量读取私钥、可选口令与公钥，
// 兼容 OpenSSH、加密/未加密 PKCS#8 PEM 及原始 Hex/Base64 五种私钥格式，
// 并约束所有密钥材料和口令不得进入命令行参数、stdout、stderr 或错误消息。
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	envPrivateKey = "RELEASE_SIGNING_PRIVATE_KEY"
	envPassphrase = "RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE"
	envPublicKey  = "RELEASE_SIGNING_PUBLIC_KEY"

	// 通过受控环境变量向 openssl 传递加密 PKCS#8 解密口令，避免暴露在进程命令行参数中。
	opensslPassphraseEnv  = "QMS_PKCS8_PASSPHRASE"
	opensslDecryptTimeout = 30 * time.Second

	errMissingPassphrase         = "已加密的 Ed25519 私钥需要设置环境变量 RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE"
	unencryptedPassphraseWarning = "警告：已设置 RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE，但 RELEASE_SIGNING_PRIVATE_KEY 未加密"
)

// pkcs8DecryptFunc 抽象加密 PKCS#8 PEM 的解密步骤，默认使用 OpenSSL，便于单元测试注入替身。
type pkcs8DecryptFunc func(pemText, passphrase string) ([]byte, error)

func main() {
	if err := run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, decryptPKCS8WithOpenSSL); err != nil {
		fmt.Fprintf(os.Stderr, "release-sign：%v\n", err)
		os.Exit(1)
	}
}

// run 分发 derive-pubkey 与 sign 子命令；derive-pubkey 仅向 stdout 输出纯 64 位小写 Hex 公钥与换行，供 CI 直接消费。
func run(args []string, getenv func(string) string, stdout, stderr io.Writer, decryptPKCS8 pkcs8DecryptFunc) error {
	if len(args) == 0 {
		return errors.New("用法：release-sign <derive-pubkey | sign <checksums-path> <sig-path>>")
	}

	switch args[0] {
	case "derive-pubkey":
		if len(args) != 1 {
			return errors.New("用法：release-sign derive-pubkey")
		}
		_, pub, err := loadAndValidateSigningKey(getenv, stderr, decryptPKCS8)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%s\n", hex.EncodeToString(pub))
		return err

	case "sign":
		if len(args) != 3 || args[1] == "" || args[2] == "" {
			return errors.New("用法：release-sign sign <checksums-path> <sig-path>")
		}
		priv, pub, err := loadAndValidateSigningKey(getenv, stderr, decryptPKCS8)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("读取校验和文件失败：%w", err)
		}
		sig := ed25519.Sign(priv, data)
		// 落盘前使用派生公钥自检签名，防止异常私钥材料产出不可验证的签名文件。
		if len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, data, sig) {
			return errors.New("Ed25519 签名自检失败")
		}
		if err := os.WriteFile(args[2], sig, 0o644); err != nil {
			return fmt.Errorf("写入签名文件失败：%w", err)
		}
		return nil

	default:
		return fmt.Errorf("未知子命令 %q（仅支持 derive-pubkey 或 sign）", args[0])
	}
}

// loadAndValidateSigningKey 从环境变量加载并解析签名私钥、派生公钥，并在配置了 RELEASE_SIGNING_PUBLIC_KEY 时核对一致。
func loadAndValidateSigningKey(getenv func(string) string, stderr io.Writer, decryptPKCS8 pkcs8DecryptFunc) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	// 仅对密钥文本和公钥文本做换行与首尾空白规范化；口令按原样透传，保留首尾空格以兼容含空格口令。
	priv, err := parsePrivateKey(getenv(envPrivateKey), getenv(envPassphrase), stderr, decryptPKCS8)
	if err != nil {
		return nil, nil, err
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, nil, errors.New("无法从 Ed25519 私钥派生公钥")
	}
	if err := validateConfiguredPublicKey(pub, getenv(envPublicKey)); err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

func normalizeKeyText(raw string) string {
	return strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
}

func warnUnusedPassphrase(stderr io.Writer, passphrase string) {
	if passphrase != "" && stderr != nil {
		fmt.Fprintln(stderr, unencryptedPassphraseWarning)
	}
}

// validateEd25519PrivateKey 校验 64 字节原始私钥的 seed 与后半段公钥字节完全一致，避免损坏私钥静默签出异常结果。
func validateEd25519PrivateKey(raw []byte) (ed25519.PrivateKey, error) {
	if len(raw) != ed25519.PrivateKeySize {
		return nil, errors.New("Ed25519 私钥长度无效")
	}
	expected := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	if subtle.ConstantTimeCompare(expected, raw) != 1 {
		return nil, errors.New("Ed25519 私钥字节不一致")
	}
	return expected, nil
}

func extractEd25519PrivateKey(rawKey any, formatName string) (ed25519.PrivateKey, error) {
	switch k := rawKey.(type) {
	case ed25519.PrivateKey:
		return validateEd25519PrivateKey(k)
	case *ed25519.PrivateKey:
		if k == nil {
			return nil, fmt.Errorf("%s 私钥为空", formatName)
		}
		return validateEd25519PrivateKey(*k)
	default:
		return nil, fmt.Errorf("%s 私钥不是 Ed25519 类型", formatName)
	}
}

// validateConfiguredPublicKey 在配置了 RELEASE_SIGNING_PUBLIC_KEY 时使用常量时间比对核验其与派生公钥一致。
func validateConfiguredPublicKey(derived ed25519.PublicKey, rawConfigured string) error {
	configured := normalizeKeyText(rawConfigured)
	if configured == "" {
		return nil
	}
	wantPub, err := hex.DecodeString(configured)
	if err != nil || len(wantPub) != ed25519.PublicKeySize {
		return errors.New("RELEASE_SIGNING_PUBLIC_KEY 必须是 64 位十六进制 Ed25519 公钥")
	}
	if subtle.ConstantTimeCompare(derived, wantPub) != 1 {
		return errors.New("RELEASE_SIGNING_PUBLIC_KEY 与 RELEASE_SIGNING_PRIVATE_KEY 不匹配")
	}
	return nil
}

// parsePrivateKey 按 PEM（OpenSSH / 加密或未加密 PKCS#8）、原始 Hex、原始 Base64 的顺序解析 Ed25519 私钥。
// 所有返回错误均固定为脱敏文案，不回显私钥内容、解码字节或口令。
func parsePrivateKey(raw, passphrase string, stderr io.Writer, decryptPKCS8 pkcs8DecryptFunc) (ed25519.PrivateKey, error) {
	normalized := normalizeKeyText(raw)
	if normalized == "" {
		return nil, errors.New("环境变量 RELEASE_SIGNING_PRIVATE_KEY 为空")
	}
	if decryptPKCS8 == nil {
		decryptPKCS8 = decryptPKCS8WithOpenSSL
	}

	if strings.HasPrefix(normalized, "-----BEGIN") {
		block, _ := pem.Decode([]byte(normalized))
		if block == nil {
			return nil, errors.New("无效的 PEM 私钥块")
		}

		switch block.Type {
		case "OPENSSH PRIVATE KEY":
			return parseOpenSSHPrivateKey(normalized, passphrase, stderr)
		case "ENCRYPTED PRIVATE KEY":
			return parseEncryptedPKCS8PrivateKey(normalized, passphrase, decryptPKCS8)
		case "PRIVATE KEY":
			return parseUnencryptedPKCS8PrivateKey(block.Bytes, passphrase, stderr)
		default:
			return nil, errors.New("不支持的 PEM 私钥类型")
		}
	}

	if b, err := hex.DecodeString(normalized); err == nil {
		switch len(b) {
		case ed25519.SeedSize:
			warnUnusedPassphrase(stderr, passphrase)
			return ed25519.NewKeyFromSeed(b), nil
		case ed25519.PrivateKeySize:
			priv, err := validateEd25519PrivateKey(b)
			if err != nil {
				return nil, err
			}
			warnUnusedPassphrase(stderr, passphrase)
			return priv, nil
		}
	}

	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(normalized); err == nil {
			switch len(b) {
			case ed25519.SeedSize:
				warnUnusedPassphrase(stderr, passphrase)
				return ed25519.NewKeyFromSeed(b), nil
			case ed25519.PrivateKeySize:
				priv, err := validateEd25519PrivateKey(b)
				if err != nil {
					return nil, err
				}
				warnUnusedPassphrase(stderr, passphrase)
				return priv, nil
			}
		}
	}

	return nil, errors.New("不支持的 Ed25519 私钥格式")
}

// parseOpenSSHPrivateKey 解析无口令或带口令加密的 OpenSSH Ed25519 私钥。
func parseOpenSSHPrivateKey(pemText, passphrase string, stderr io.Writer) (ed25519.PrivateKey, error) {
	rawKey, err := ssh.ParseRawPrivateKey([]byte(pemText))
	if err == nil {
		priv, extractErr := extractEd25519PrivateKey(rawKey, "OpenSSH")
		if extractErr != nil {
			return nil, extractErr
		}
		warnUnusedPassphrase(stderr, passphrase)
		return priv, nil
	}

	if _, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok {
		if passphrase == "" {
			return nil, errors.New(errMissingPassphrase)
		}
		decrypted, decryptErr := ssh.ParseRawPrivateKeyWithPassphrase([]byte(pemText), []byte(passphrase))
		if decryptErr != nil {
			if errors.Is(decryptErr, x509.IncorrectPasswordError) {
				return nil, errors.New("解密 OpenSSH 私钥失败：口令错误")
			}
			return nil, errors.New("解密 OpenSSH 私钥失败")
		}
		return extractEd25519PrivateKey(decrypted, "OpenSSH")
	}

	return nil, errors.New("解析 OpenSSH 私钥失败")
}

// parseUnencryptedPKCS8PrivateKey 解析未加密 PKCS#8 DER 私钥；若额外设置了口令则向 stderr 发出告警。
func parseUnencryptedPKCS8PrivateKey(derBytes []byte, passphrase string, stderr io.Writer) (ed25519.PrivateKey, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(derBytes)
	if err != nil {
		return nil, errors.New("解析 PKCS#8 私钥失败")
	}
	priv, err := extractEd25519PrivateKey(parsed, "PKCS#8")
	if err != nil {
		return nil, err
	}
	warnUnusedPassphrase(stderr, passphrase)
	return priv, nil
}

// parseEncryptedPKCS8PrivateKey 解密加密 PKCS#8 PEM 并校验解密后的密钥为 Ed25519。
func parseEncryptedPKCS8PrivateKey(pemText, passphrase string, decryptPKCS8 pkcs8DecryptFunc) (ed25519.PrivateKey, error) {
	if passphrase == "" {
		return nil, errors.New(errMissingPassphrase)
	}
	derBytes, err := decryptPKCS8(pemText, passphrase)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(derBytes)
	if err != nil {
		// OpenSSL 3.x 的 openssl pkey -outform DER 对 RSA/ECDSA 可能输出传统 PKCS#1 或 SEC1 DER，
		// 此处显式识别以便给出“非 Ed25519”错误，避免误报为一般解析失败。
		if _, rsaErr := x509.ParsePKCS1PrivateKey(derBytes); rsaErr == nil {
			return nil, errors.New("PKCS#8 私钥不是 Ed25519 类型")
		}
		if _, ecErr := x509.ParseECPrivateKey(derBytes); ecErr == nil {
			return nil, errors.New("PKCS#8 私钥不是 Ed25519 类型")
		}
		return nil, errors.New("解析已解密的 PKCS#8 私钥失败")
	}
	return extractEd25519PrivateKey(parsed, "PKCS#8")
}

// decryptPKCS8WithOpenSSL 调用外部 openssl pkey 将加密 PKCS#8 PEM 解密为 DER。
// 口令仅通过隔离的环境变量传入并施加超时限制，且绝不把 openssl stderr 回显到错误中。
func decryptPKCS8WithOpenSSL(pemText, passphrase string) ([]byte, error) {
	// 操作系统环境变量以 NUL 终止，先显式拦截含 NUL 字节的口令，避免被截断或触发底层调用异常。
	if strings.ContainsRune(passphrase, 0) {
		return nil, errors.New("解密 PKCS#8 私钥失败：口令包含 NUL 字节")
	}

	ctx, cancel := context.WithTimeout(context.Background(), opensslDecryptTimeout)
	defer cancel()

	// 通过环境变量而非 -passin pass:... 传递口令，避免敏感口令暴露在进程命令行参数中。
	cmd := exec.CommandContext(ctx, "openssl", "pkey", "-inform", "PEM", "-outform", "DER", "-passin", "env:"+opensslPassphraseEnv)
	cmd.Stdin = strings.NewReader(pemText + "\n")
	cmd.Env = withEnv(os.Environ(), opensslPassphraseEnv, passphrase)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("解密 PKCS#8 私钥失败：未找到 openssl 可执行文件")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("解密 PKCS#8 私钥失败：openssl 解密超时")
		}
		return nil, errors.New("解密 PKCS#8 私钥失败：口令错误或私钥无效")
	}
	if stdout.Len() == 0 {
		return nil, errors.New("解密 PKCS#8 私钥失败：openssl 输出为空")
	}
	return stdout.Bytes(), nil
}

// withEnv 返回替换指定环境变量后的新切片，按不区分大小写去重以兼容 Windows 并防止旧条目覆盖口令。
func withEnv(base []string, key, value string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, key) {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, key+"="+value)
	return env
}
