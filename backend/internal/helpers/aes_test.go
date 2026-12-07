package helpers

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

func encodeAESTestURLBase64(data []byte) string {
	encoded := base64.StdEncoding.EncodeToString(data)
	encoded = strings.ReplaceAll(encoded, "+", "-")
	encoded = strings.ReplaceAll(encoded, "/", "_")
	return strings.TrimRight(encoded, "=")
}

func encryptRawBlockForTest(t *testing.T, keyText string, iv, plaintextWithRawPad []byte) string {
	t.Helper()
	if len(iv) != aes.BlockSize || len(plaintextWithRawPad) == 0 || len(plaintextWithRawPad)%aes.BlockSize != 0 {
		t.Fatalf("测试输入长度无效: iv=%d body=%d", len(iv), len(plaintextWithRawPad))
	}
	keyHash := sha256.Sum256([]byte(keyText))
	block, err := aes.NewCipher(keyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, aes.BlockSize+len(plaintextWithRawPad))
	copy(out[:aes.BlockSize], iv)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out[aes.BlockSize:], plaintextWithRawPad)
	return encodeAESTestURLBase64(out)
}

func TestAESRoundTrip(t *testing.T) {
	key := "test-aes-key"
	cases := []struct {
		name      string
		plaintext string
	}{
		{name: "空字符串", plaintext: ""},
		{name: "短字符串", plaintext: "hello"},
		{name: "单块整倍数", plaintext: "0123456789abcdef"},
		{name: "多块含中文JSON", plaintext: `{"state":"abc-123","user":"测试用户","extra":"0123456789abcdef"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encrypted, err := EncryptWithKey(tc.plaintext, key)
			if err != nil {
				t.Fatalf("EncryptWithKey() error = %v", err)
			}
			decrypted, err := DecryptWithKey(encrypted, key)
			if err != nil {
				t.Fatalf("DecryptWithKey() error = %v", err)
			}
			if decrypted != tc.plaintext {
				t.Fatalf("DecryptWithKey() = %q, want %q", decrypted, tc.plaintext)
			}
		})
	}
}

func TestAESDecryptRejectsInvalidInputsAndTamperedPadding(t *testing.T) {
	const key = "test-aes-key"
	iv := []byte("0123456789abcdef")

	for _, tc := range []struct {
		name    string
		encoded string
	}{
		{name: "0字节密文", encoded: encodeAESTestURLBase64(nil)},
		{name: "15字节短密文", encoded: encodeAESTestURLBase64(make([]byte, 15))},
		{name: "16字节仅IV不panic", encoded: encodeAESTestURLBase64(make([]byte, aes.BlockSize))},
		{name: "31字节非块倍数", encoded: encodeAESTestURLBase64(make([]byte, 31))},
		{name: "33字节非块倍数", encoded: encodeAESTestURLBase64(make([]byte, 33))},
		{name: "非法Base64", encoded: "%%%not-base64%%%"},
		{
			name:    "填充长度为0",
			encoded: encryptRawBlockForTest(t, key, iv, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 0}),
		},
		{
			name:    "填充长度超过块大小",
			encoded: encryptRawBlockForTest(t, key, iv, []byte{17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17, 17}),
		},
		{
			name:    "填充长度极大字节200",
			encoded: encryptRawBlockForTest(t, key, iv, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 200}),
		},
		{
			name:    "被篡改的PKCS7填充字节",
			encoded: encryptRawBlockForTest(t, key, iv, []byte{'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 3, 4, 4, 4}),
		},
		{
			name:    "多块密文尾块填充损坏",
			encoded: encryptRawBlockForTest(t, key, iv, append([]byte("0123456789abcdef"), 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm', 'n', 1, 2)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecryptWithKey(tc.encoded, key); err == nil {
				t.Fatalf("DecryptWithKey(%s) error = nil, want error", tc.name)
			}
		})
	}

	if _, err := DecryptWithKey("abc", ""); err == nil {
		t.Fatal("空密钥解密应返回错误")
	}

	encrypted, err := EncryptWithKey("secret", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptWithKey(encrypted, "wrong-key"); err == nil {
		t.Fatal("错误密钥解密应返回错误")
	}
}
