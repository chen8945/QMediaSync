package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func generateTestEd25519Key(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate Ed25519 key: %v", err)
	}
	return pub, priv
}

func marshalOpenSSHKey(t *testing.T, key any, passphrase string) string {
	t.Helper()
	var (
		block *pem.Block
		err   error
	)
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(key, "test-release-sign")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "test-release-sign", []byte(passphrase))
	}
	if err != nil {
		t.Fatalf("marshal OpenSSH key: %v", err)
	}
	return string(pem.EncodeToMemory(block))
}

func marshalPKCS8PEM(t *testing.T, key any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS#8 key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	}))
}

func makeEnv(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func assertNoSecretLeak(t *testing.T, output string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(output, secret) {
			t.Fatalf("output leaked secret material %q in %q", secret, output)
		}
	}
}

func TestParsePrivateKey_AllFormats(t *testing.T) {
	pub, priv := generateTestEd25519Key(t)
	wantPubHex := hex.EncodeToString(pub)
	seed := priv.Seed()

	openSSHUnencrypted := marshalOpenSSHKey(t, priv, "")
	pkcs8PEM := marshalPKCS8PEM(t, priv)
	pkcs8CRLF := strings.ReplaceAll(pkcs8PEM, "\n", "\r\n")
	openSSHCRLF := strings.ReplaceAll(openSSHUnencrypted, "\n", "\r\n")

	cases := []struct {
		name string
		raw  string
	}{
		{name: "OpenSSH unencrypted", raw: openSSHUnencrypted},
		{name: "OpenSSH unencrypted CRLF", raw: "\r\n" + openSSHCRLF + "\r\n"},
		{name: "PKCS8 PEM", raw: pkcs8PEM},
		{name: "PKCS8 PEM CRLF", raw: "  \r\n" + pkcs8CRLF + "\r\n  "},
		{name: "Raw Hex 32-byte seed", raw: hex.EncodeToString(seed)},
		{name: "Raw Hex 64-byte key", raw: strings.ToUpper(hex.EncodeToString(priv))},
		{name: "Raw Base64 StdEncoding 32-byte seed", raw: base64.StdEncoding.EncodeToString(seed)},
		{name: "Raw Base64 RawStdEncoding 32-byte seed", raw: base64.RawStdEncoding.EncodeToString(seed)},
		{name: "Raw Base64 StdEncoding 64-byte key", raw: base64.StdEncoding.EncodeToString(priv)},
		{name: "Raw Base64 RawStdEncoding 64-byte key", raw: base64.RawStdEncoding.EncodeToString(priv)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			got, err := parsePrivateKey(tc.raw, "", &stderr, nil)
			if err != nil {
				t.Fatalf("parsePrivateKey failed: %v", err)
			}
			gotPub := got.Public().(ed25519.PublicKey)
			if hex.EncodeToString(gotPub) != wantPubHex {
				t.Fatalf("public key mismatch: got %s, want %s", hex.EncodeToString(gotPub), wantPubHex)
			}
			if stderr.Len() != 0 {
				t.Fatalf("expected no stderr output, got %q", stderr.String())
			}
		})
	}
}

func TestParsePrivateKey_OpenSSHEncrypted(t *testing.T) {
	pub, priv := generateTestEd25519Key(t)
	wantPubHex := hex.EncodeToString(pub)
	passphrase := "  top-secret passphrase with spaces  "
	encryptedPEM := marshalOpenSSHKey(t, priv, passphrase)

	t.Run("correct passphrase succeeds without warning", func(t *testing.T) {
		var stderr bytes.Buffer
		got, err := parsePrivateKey(strings.ReplaceAll(encryptedPEM, "\n", "\r\n"), passphrase, &stderr, nil)
		if err != nil {
			t.Fatalf("expected decrypt success, got: %v", err)
		}
		if gotHex := hex.EncodeToString(got.Public().(ed25519.PublicKey)); gotHex != wantPubHex {
			t.Fatalf("pubkey mismatch: got %s, want %s", gotHex, wantPubHex)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}
	})

	t.Run("missing passphrase fails", func(t *testing.T) {
		var stderr bytes.Buffer
		_, err := parsePrivateKey(encryptedPEM, "", &stderr, nil)
		if err == nil {
			t.Fatal("expected error for missing passphrase")
		}
		if err.Error() != errMissingPassphrase {
			t.Fatalf("unexpected error: got %q, want %q", err.Error(), errMissingPassphrase)
		}
		assertNoSecretLeak(t, err.Error()+stderr.String(), passphrase, hex.EncodeToString(priv.Seed()))
	})

	t.Run("wrong passphrase fails without leaking secret", func(t *testing.T) {
		wrongPass := "wrong-super-secret-passphrase-987654"
		var stderr bytes.Buffer
		_, err := parsePrivateKey(encryptedPEM, wrongPass, &stderr, nil)
		if err == nil {
			t.Fatal("expected error for wrong passphrase")
		}
		if !strings.Contains(err.Error(), "口令错误") {
			t.Fatalf("expected Chinese wrong-passphrase error, got: %v", err)
		}
		assertNoSecretLeak(t, err.Error()+stderr.String(), wrongPass, passphrase, hex.EncodeToString(priv.Seed()))
	})

	t.Run("trimmed passphrase fails because whitespace is preserved", func(t *testing.T) {
		trimmed := strings.TrimSpace(passphrase)
		var stderr bytes.Buffer
		_, err := parsePrivateKey(encryptedPEM, trimmed, &stderr, nil)
		if err == nil {
			t.Fatal("expected error when surrounding spaces in passphrase are omitted")
		}
		assertNoSecretLeak(t, err.Error()+stderr.String(), trimmed, passphrase)
	})
}

func TestParsePrivateKey_EncryptedPKCS8_MockDecryptor(t *testing.T) {
	pub, priv := generateTestEd25519Key(t)
	wantPubHex := hex.EncodeToString(pub)
	validDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal PKCS#8 DER: %v", err)
	}
	fakeEncryptedPEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "ENCRYPTED PRIVATE KEY",
		Bytes: []byte("opaque-encrypted-pkcs8-payload"),
	}))
	passphrase := "  pkcs8 secret pass  "

	t.Run("missing passphrase fails before invoking decryptor", func(t *testing.T) {
		called := false
		decryptor := func(_, _ string) ([]byte, error) {
			called = true
			return nil, errors.New("should not be called")
		}
		_, err := parsePrivateKey(fakeEncryptedPEM, "", nil, decryptor)
		if err == nil || err.Error() != errMissingPassphrase {
			t.Fatalf("unexpected error: got %v, want %q", err, errMissingPassphrase)
		}
		if called {
			t.Fatal("decryptor should not be invoked when passphrase is empty")
		}
	})

	t.Run("correct passphrase succeeds via decryptor", func(t *testing.T) {
		var gotPass string
		var stderr bytes.Buffer
		decryptor := func(pemText, pass string) ([]byte, error) {
			gotPass = pass
			if !strings.HasPrefix(pemText, "-----BEGIN ENCRYPTED PRIVATE KEY-----") {
				return nil, errors.New("unexpected PEM header")
			}
			return validDER, nil
		}
		got, err := parsePrivateKey(fakeEncryptedPEM, passphrase, &stderr, decryptor)
		if err != nil {
			t.Fatalf("expected success, got: %v", err)
		}
		if gotPass != passphrase {
			t.Fatalf("passphrase was modified: got %q, want %q", gotPass, passphrase)
		}
		if gotHex := hex.EncodeToString(got.Public().(ed25519.PublicKey)); gotHex != wantPubHex {
			t.Fatalf("pubkey mismatch: got %s, want %s", gotHex, wantPubHex)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}
	})

	t.Run("wrong passphrase fails cleanly", func(t *testing.T) {
		wrongPass := "wrong-pkcs8-passphrase-12345"
		decryptor := func(_, _ string) ([]byte, error) {
			return nil, errors.New("解密 PKCS#8 私钥失败：口令错误或私钥无效")
		}
		_, err := parsePrivateKey(fakeEncryptedPEM, wrongPass, nil, decryptor)
		if err == nil {
			t.Fatal("expected error for wrong passphrase")
		}
		assertNoSecretLeak(t, err.Error(), wrongPass, passphrase)
	})

	t.Run("non-Ed25519 decrypted PKCS8 key is rejected", func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate ECDSA key: %v", err)
		}
		ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
		if err != nil {
			t.Fatalf("marshal ECDSA PKCS#8: %v", err)
		}
		decryptor := func(_, _ string) ([]byte, error) {
			return ecDER, nil
		}
		_, err = parsePrivateKey(fakeEncryptedPEM, passphrase, nil, decryptor)
		if err == nil || err.Error() != "PKCS#8 私钥不是 Ed25519 类型" {
			t.Fatalf("expected non-Ed25519 error, got: %v", err)
		}
	})

	t.Run("decrypted PKCS1 RSA DER is rejected as non-Ed25519", func(t *testing.T) {
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate RSA key: %v", err)
		}
		rsaDER := x509.MarshalPKCS1PrivateKey(rsaKey)
		decryptor := func(_, _ string) ([]byte, error) {
			return rsaDER, nil
		}
		_, err = parsePrivateKey(fakeEncryptedPEM, passphrase, nil, decryptor)
		if err == nil || err.Error() != "PKCS#8 私钥不是 Ed25519 类型" {
			t.Fatalf("expected non-Ed25519 error, got: %v", err)
		}
	})

	t.Run("decrypted SEC1 ECDSA DER is rejected as non-Ed25519", func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate ECDSA key: %v", err)
		}
		ecSec1DER, err := x509.MarshalECPrivateKey(ecKey)
		if err != nil {
			t.Fatalf("marshal SEC1 ECDSA key: %v", err)
		}
		decryptor := func(_, _ string) ([]byte, error) {
			return ecSec1DER, nil
		}
		_, err = parsePrivateKey(fakeEncryptedPEM, passphrase, nil, decryptor)
		if err == nil || err.Error() != "PKCS#8 私钥不是 Ed25519 类型" {
			t.Fatalf("expected non-Ed25519 error, got: %v", err)
		}
	})
}

func TestWithEnv(t *testing.T) {
	t.Run("adds new variable preserving existing entries", func(t *testing.T) {
		base := []string{"PATH=/usr/bin", "HOME=/root"}
		got := withEnv(base, "QMS_PKCS8_PASSPHRASE", "secret")
		want := []string{"PATH=/usr/bin", "HOME=/root", "QMS_PKCS8_PASSPHRASE=secret"}
		if len(got) != len(want) {
			t.Fatalf("unexpected len: got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("entry %d mismatch: got %q, want %q", i, got[i], want[i])
			}
		}
	})

	t.Run("replaces existing variables case-insensitively without duplicates", func(t *testing.T) {
		base := []string{
			"PATH=/usr/bin",
			"qms_pkcs8_passphrase=old-lower",
			"OTHER=keep",
			"QMS_PKCS8_PASSPHRASE=old-upper",
		}
		got := withEnv(base, "QMS_PKCS8_PASSPHRASE", "new-secret")
		want := []string{
			"PATH=/usr/bin",
			"OTHER=keep",
			"QMS_PKCS8_PASSPHRASE=new-secret",
		}
		if len(got) != len(want) {
			t.Fatalf("unexpected len: got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("entry %d mismatch: got %q, want %q", i, got[i], want[i])
			}
		}
	})
}

func TestDecryptPKCS8WithOpenSSL_RejectsNULPassphrase(t *testing.T) {
	badPass := "abc\x00def"
	_, err := decryptPKCS8WithOpenSSL("-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----", badPass)
	if err == nil {
		t.Fatal("expected error for passphrase containing NUL byte")
	}
	if !strings.Contains(err.Error(), "NUL 字节") {
		t.Fatalf("unexpected error: %v", err)
	}
	assertNoSecretLeak(t, err.Error(), badPass, "abc", "def")
}

func TestParsePrivateKey_EncryptedPKCS8_RealOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl executable not in PATH; real openssl integration test skipped")
	}

	const testPassEnv = "QMS_TEST_OPENSSL_PASS"
	passphrase := "  real-openssl-passphrase-!@#  "

	genCmd := exec.Command("openssl", "genpkey", "-algorithm", "ED25519", "-aes-256-cbc", "-pass", "env:"+testPassEnv)
	genCmd.Env = withEnv(os.Environ(), testPassEnv, passphrase)
	encryptedPEMBytes, err := genCmd.Output()
	if err != nil {
		t.Fatalf("openssl genpkey failed: %v", err)
	}
	encryptedPEM := string(encryptedPEMBytes)
	if !strings.Contains(encryptedPEM, "-----BEGIN ENCRYPTED PRIVATE KEY-----") {
		t.Fatalf("expected ENCRYPTED PRIVATE KEY header, got: %q", encryptedPEM)
	}

	t.Run("correct passphrase with CRLF succeeds", func(t *testing.T) {
		var stderr bytes.Buffer
		crlfPEM := strings.ReplaceAll(strings.ReplaceAll(encryptedPEM, "\r\n", "\n"), "\n", "\r\n")
		priv, err := parsePrivateKey(crlfPEM, passphrase, &stderr, decryptPKCS8WithOpenSSL)
		if err != nil {
			t.Fatalf("expected real openssl decrypt success, got: %v", err)
		}
		if len(priv) != ed25519.PrivateKeySize {
			t.Fatalf("unexpected key size: %d", len(priv))
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}

		// 验证解密结果可用于真实签名和验签。
		msg := []byte("checksums payload")
		sig := ed25519.Sign(priv, msg)
		if !ed25519.Verify(priv.Public().(ed25519.PublicKey), msg, sig) {
			t.Fatal("ed25519 verification failed for openssl-decrypted key")
		}
	})

	t.Run("missing passphrase fails", func(t *testing.T) {
		_, err := parsePrivateKey(encryptedPEM, "", nil, decryptPKCS8WithOpenSSL)
		if err == nil || err.Error() != errMissingPassphrase {
			t.Fatalf("unexpected error: got %v, want %q", err, errMissingPassphrase)
		}
	})

	t.Run("wrong passphrase fails without leaking secret", func(t *testing.T) {
		wrongPass := "wrong-openssl-secret-xyz"
		_, err := parsePrivateKey(encryptedPEM, wrongPass, nil, decryptPKCS8WithOpenSSL)
		if err == nil {
			t.Fatal("expected error for wrong passphrase")
		}
		assertNoSecretLeak(t, err.Error(), wrongPass, passphrase, encryptedPEM)
	})

	t.Run("encrypted ECDSA PKCS8 key is rejected", func(t *testing.T) {
		ecCmd := exec.Command("openssl", "genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256", "-aes-256-cbc", "-pass", "env:"+testPassEnv)
		ecCmd.Env = withEnv(os.Environ(), testPassEnv, passphrase)
		ecPEM, err := ecCmd.Output()
		if err != nil {
			t.Fatalf("openssl genpkey EC failed: %v", err)
		}
		_, err = parsePrivateKey(string(ecPEM), passphrase, nil, decryptPKCS8WithOpenSSL)
		if err == nil || !strings.Contains(err.Error(), "不是 Ed25519 类型") {
			t.Fatalf("expected non-Ed25519 error, got: %v", err)
		}
	})
}

func TestParsePrivateKey_UnencryptedWithPassphraseEmitsWarning(t *testing.T) {
	pub, priv := generateTestEd25519Key(t)
	wantPubHex := hex.EncodeToString(pub)
	unusedPass := "unused-secret-passphrase-999"

	cases := []struct {
		name string
		raw  string
	}{
		{name: "OpenSSH", raw: marshalOpenSSHKey(t, priv, "")},
		{name: "PKCS8 PEM", raw: marshalPKCS8PEM(t, priv)},
		{name: "Raw Hex", raw: hex.EncodeToString(priv.Seed())},
		{name: "Raw Base64", raw: base64.RawStdEncoding.EncodeToString(priv)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			got, err := parsePrivateKey(tc.raw, unusedPass, &stderr, nil)
			if err != nil {
				t.Fatalf("expected success, got: %v", err)
			}
			if gotHex := hex.EncodeToString(got.Public().(ed25519.PublicKey)); gotHex != wantPubHex {
				t.Fatalf("pubkey mismatch: got %s, want %s", gotHex, wantPubHex)
			}
			if !strings.Contains(stderr.String(), unencryptedPassphraseWarning) {
				t.Fatalf("expected warning in stderr, got %q", stderr.String())
			}
			assertNoSecretLeak(t, stderr.String(), unusedPass, hex.EncodeToString(priv.Seed()))
		})
	}
}

func TestParsePrivateKey_RejectsInvalidAndNonEd25519Keys(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ECDSA key: %v", err)
	}
	ecSec1DER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatalf("marshal SEC1 EC key: %v", err)
	}
	ecSec1PEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "EC PRIVATE KEY",
		Bytes: ecSec1DER,
	}))

	_, priv := generateTestEd25519Key(t)
	corrupted64 := append([]byte(nil), priv...)
	corrupted64[len(corrupted64)-1] ^= 0xff

	cases := []struct {
		name       string
		raw        string
		passphrase string
	}{
		{name: "empty key", raw: "   "},
		{name: "invalid PEM block", raw: "-----BEGIN PRIVATE KEY-----\nnot-valid-pem"},
		{name: "ECDSA OpenSSH unencrypted", raw: marshalOpenSSHKey(t, ecKey, "")},
		{name: "ECDSA OpenSSH encrypted", raw: marshalOpenSSHKey(t, ecKey, "ec-pass"), passphrase: "ec-pass"},
		{name: "ECDSA PKCS8 PEM", raw: marshalPKCS8PEM(t, ecKey)},
		{name: "ECDSA SEC1 PEM", raw: ecSec1PEM},
		{name: "inconsistent 64-byte raw hex", raw: hex.EncodeToString(corrupted64)},
		{name: "inconsistent 64-byte raw base64", raw: base64.StdEncoding.EncodeToString(corrupted64)},
		{name: "garbage raw secret", raw: "totally-not-a-key-super-secret-token-xyz"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			_, err := parsePrivateKey(tc.raw, tc.passphrase, &stderr, nil)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			assertNoSecretLeak(t, err.Error()+stderr.String(), tc.passphrase, strings.TrimSpace(tc.raw))
		})
	}
}

func TestExtractEd25519PrivateKey_ValueAndPointer(t *testing.T) {
	_, priv := generateTestEd25519Key(t)
	privPtr := &priv

	gotVal, err := extractEd25519PrivateKey(priv, "test")
	if err != nil || !bytes.Equal(gotVal, priv) {
		t.Fatalf("value extraction failed: err=%v", err)
	}

	gotPtr, err := extractEd25519PrivateKey(privPtr, "test")
	if err != nil || !bytes.Equal(gotPtr, priv) {
		t.Fatalf("pointer extraction failed: err=%v", err)
	}

	var nilPtr *ed25519.PrivateKey
	if _, err := extractEd25519PrivateKey(nilPtr, "test"); err == nil {
		t.Fatal("expected error for nil *ed25519.PrivateKey")
	}

	shortKey := ed25519.PrivateKey(make([]byte, 16))
	if _, err := extractEd25519PrivateKey(&shortKey, "test"); err == nil {
		t.Fatal("expected error for invalid length *ed25519.PrivateKey")
	}
}

func TestRun_DerivePubkeyAndSignEndToEnd(t *testing.T) {
	pub, priv := generateTestEd25519Key(t)
	wantPubHex := hex.EncodeToString(pub)
	passphrase := "end-to-end-signing-passphrase"
	encryptedOpenSSH := marshalOpenSSHKey(t, priv, passphrase)

	otherPub, _ := generateTestEd25519Key(t)
	wrongPubHex := hex.EncodeToString(otherPub)

	t.Run("derive-pubkey outputs lowercase hex with newline and validates uppercase pubkey", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		env := makeEnv(map[string]string{
			envPrivateKey: encryptedOpenSSH,
			envPassphrase: passphrase,
			envPublicKey:  "  " + strings.ToUpper(wantPubHex) + "\r\n",
		})
		if err := run([]string{"derive-pubkey"}, env, &stdout, &stderr, nil); err != nil {
			t.Fatalf("derive-pubkey failed: %v", err)
		}
		if stdout.String() != wantPubHex+"\n" {
			t.Fatalf("unexpected stdout: got %q, want %q", stdout.String(), wantPubHex+"\n")
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}
	})

	t.Run("derive-pubkey fails on public key mismatch", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		env := makeEnv(map[string]string{
			envPrivateKey: encryptedOpenSSH,
			envPassphrase: passphrase,
			envPublicKey:  wrongPubHex,
		})
		err := run([]string{"derive-pubkey"}, env, &stdout, &stderr, nil)
		if err == nil || !strings.Contains(err.Error(), "不匹配") {
			t.Fatalf("expected mismatch error, got: %v", err)
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected no stdout on mismatch, got %q", stdout.String())
		}
		assertNoSecretLeak(t, err.Error()+stderr.String(), passphrase)
	})

	t.Run("derive-pubkey fails on invalid public key hex", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		env := makeEnv(map[string]string{
			envPrivateKey: encryptedOpenSSH,
			envPassphrase: passphrase,
			envPublicKey:  "not-valid-hex",
		})
		err := run([]string{"derive-pubkey"}, env, &stdout, &stderr, nil)
		if err == nil || !strings.Contains(err.Error(), "64 位十六进制 Ed25519 公钥") {
			t.Fatalf("expected invalid public key error, got: %v", err)
		}
	})

	t.Run("sign writes raw 64-byte verifiable signature", func(t *testing.T) {
		dir := t.TempDir()
		checksumsPath := filepath.Join(dir, "checksums.txt")
		sigPath := filepath.Join(dir, "checksums.txt.sig")
		payload := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  QMediaSync_linux_x86_64.tar.gz\n")
		if err := os.WriteFile(checksumsPath, payload, 0o644); err != nil {
			t.Fatalf("write checksums fixture: %v", err)
		}

		var stdout, stderr bytes.Buffer
		env := makeEnv(map[string]string{
			envPrivateKey: encryptedOpenSSH,
			envPassphrase: passphrase,
			envPublicKey:  strings.ToUpper(wantPubHex),
		})
		if err := run([]string{"sign", checksumsPath, sigPath}, env, &stdout, &stderr, nil); err != nil {
			t.Fatalf("sign failed: %v", err)
		}
		if stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("expected quiet sign, got stdout=%q stderr=%q", stdout.String(), stderr.String())
		}

		sig, err := os.ReadFile(sigPath)
		if err != nil {
			t.Fatalf("read generated signature: %v", err)
		}
		if len(sig) != ed25519.SignatureSize {
			t.Fatalf("signature size mismatch: got %d, want %d", len(sig), ed25519.SignatureSize)
		}
		if !ed25519.Verify(pub, payload, sig) {
			t.Fatal("ed25519.Verify failed for generated signature")
		}
	})

	t.Run("sign does not write signature on public key mismatch", func(t *testing.T) {
		dir := t.TempDir()
		checksumsPath := filepath.Join(dir, "checksums.txt")
		sigPath := filepath.Join(dir, "checksums.txt.sig")
		if err := os.WriteFile(checksumsPath, []byte("abc  file\n"), 0o644); err != nil {
			t.Fatalf("write checksums fixture: %v", err)
		}

		var stdout, stderr bytes.Buffer
		env := makeEnv(map[string]string{
			envPrivateKey: encryptedOpenSSH,
			envPassphrase: passphrase,
			envPublicKey:  wrongPubHex,
		})
		if err := run([]string{"sign", checksumsPath, sigPath}, env, &stdout, &stderr, nil); err == nil {
			t.Fatal("expected sign to fail on public key mismatch")
		}
		if _, err := os.Stat(sigPath); !os.IsNotExist(err) {
			t.Fatalf("signature file should not exist on mismatch, stat err=%v", err)
		}
	})

	t.Run("CLI argument validation", func(t *testing.T) {
		env := makeEnv(nil)
		var stdout, stderr bytes.Buffer
		cases := []struct {
			args     []string
			wantText string
		}{
			{args: nil, wantText: "用法：release-sign"},
			{args: []string{"unknown"}, wantText: "未知子命令"},
			{args: []string{"derive-pubkey", "extra"}, wantText: "用法：release-sign derive-pubkey"},
			{args: []string{"sign"}, wantText: "用法：release-sign sign"},
			{args: []string{"sign", "only-one"}, wantText: "用法：release-sign sign"},
			{args: []string{"sign", "", "out.sig"}, wantText: "用法：release-sign sign"},
		}
		for _, tc := range cases {
			err := run(tc.args, env, &stdout, &stderr, nil)
			if err == nil {
				t.Fatalf("expected error for args %v", tc.args)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("unexpected error for args %v: got %q, want substring %q", tc.args, err.Error(), tc.wantText)
			}
		}
	})
}
