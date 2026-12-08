package updater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"qmediasync/internal/helpers"
	"qmediasync/internal/updater/github"
)

func generateTestEd25519Keypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, hex.EncodeToString(pub)
}

func TestVerifyChecksumSignatureFormats(t *testing.T) {
	_, priv, pubHex := generateTestEd25519Keypair(t)
	data := []byte("0123456789abcdef  QMediaSync_linux_x86_64.tar.gz\n")
	rawSig := ed25519.Sign(priv, data)

	cases := []struct {
		name string
		sig  []byte
	}{
		{name: "原始64字节签名", sig: rawSig},
		{name: "Hex编码签名", sig: []byte(hex.EncodeToString(rawSig) + "\n")},
		{name: "Base64编码签名", sig: []byte(base64.StdEncoding.EncodeToString(rawSig) + "\n")},
		{name: "RawBase64编码签名", sig: []byte(base64.RawStdEncoding.EncodeToString(rawSig))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := VerifyChecksumSignature(data, tc.sig, pubHex); err != nil {
				t.Fatalf("合法签名验证失败：%v", err)
			}
		})
	}

	t.Run("篡改checksums.txt必须失败", func(t *testing.T) {
		tampered := []byte("ffffffffffffffff  QMediaSync_linux_x86_64.tar.gz\n")
		if err := VerifyChecksumSignature(tampered, rawSig, pubHex); err == nil {
			t.Fatal("篡改后的 checksums.txt 应当验签失败")
		}
	})

	t.Run("错误公钥与无效格式必须失败", func(t *testing.T) {
		_, _, otherPubHex := generateTestEd25519Keypair(t)
		if err := VerifyChecksumSignature(data, rawSig, otherPubHex); err == nil {
			t.Fatal("不匹配的公钥应当验签失败")
		}
		if err := VerifyChecksumSignature(data, rawSig, ""); err == nil {
			t.Fatal("空公钥应当失败")
		}
		if err := VerifyChecksumSignature(data, rawSig, "not-hex"); err == nil {
			t.Fatal("非法公钥格式应当失败")
		}
		if err := VerifyChecksumSignature(data, []byte("bad-sig"), pubHex); err == nil {
			t.Fatal("非法签名格式应当失败")
		}
	})
}

func TestVerifyUpdatePackageWithAndWithoutPublicKey(t *testing.T) {
	oldKey := ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	t.Cleanup(func() {
		ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
	})

	archiveContent := []byte("release-archive-bytes")
	sum := sha256.Sum256(archiveContent)
	pkgName := "QMediaSync_linux_x86_64.tar.gz"
	checksumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), pkgName))

	_, priv, pubHex := generateTestEd25519Keypair(t)
	sigBody := ed25519.Sign(priv, checksumsBody)

	t.Run("配置公钥时验签与SHA-256均通过", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/checksums.txt":
				_, _ = w.Write(checksumsBody)
			case "/checksums.txt.sig":
				_, _ = w.Write(sigBody)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "", false); err != nil {
			t.Fatalf("合法签名更新包校验失败：%v", err)
		}
	})

	t.Run("配置公钥时篡改checksums.txt被拒绝", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, []byte("tampered-archive"), 0600); err != nil {
			t.Fatal(err)
		}
		tamperedSum := sha256.Sum256([]byte("tampered-archive"))
		tamperedChecksums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(tamperedSum[:]), pkgName))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/checksums.txt":
				_, _ = w.Write(tamperedChecksums)
			case "/checksums.txt.sig":
				// 使用原签名去签旧内容，模拟攻击者同时替换镜像上的包与 checksums.txt。
				_, _ = w.Write(sigBody)
			}
		}))
		defer srv.Close()

		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "", true); err == nil {
			t.Fatal("签名不匹配的篡改 checksums.txt 必须被拒绝")
		}
	})

	t.Run("配置公钥时篡改更新包被拒绝", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, []byte("corrupted-archive"), 0600); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/checksums.txt":
				_, _ = w.Write(checksumsBody)
			case "/checksums.txt.sig":
				_, _ = w.Write(sigBody)
			}
		}))
		defer srv.Close()

		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "", true); err == nil {
			t.Fatal("SHA-256 不匹配的更新包必须被拒绝")
		}
	})

	t.Run("配置公钥时缺少签名文件必须拒绝", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(checksumsBody)
		}))
		defer srv.Close()

		// 即使 requireChecksum=false（如镜像或 Windows/Docker），嵌入公钥后仍必须要求签名。
		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, "", false); err == nil {
			t.Fatal("配置发布公钥后缺少签名文件应当被拒绝")
		}
		if err := VerifyUpdatePackage(context.Background(), "", "", srv.URL+"/checksums.txt.sig", pkg, "", false); err == nil {
			t.Fatal("配置发布公钥后缺少 checksums.txt 应当被拒绝")
		}
	})

	t.Run("未配置公钥的本地开发构建发出告警且不panic", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = ""
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(checksumsBody)
		}))
		defer srv.Close()

		var logBuf bytes.Buffer
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logBuf, "", 0)}
		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, "", true); err != nil {
			t.Fatalf("未嵌入公钥时 SHA-256 校验应当通过：%v", err)
		}
		if !strings.Contains(logBuf.String(), "未嵌入发布签名公钥") {
			t.Fatalf("预期输出缺少发布签名公钥告警，实际日志：%s", logBuf.String())
		}

		// AppLogger 为 nil 时也不得 panic。
		helpers.AppLogger = nil
		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, "", true); err != nil {
			t.Fatalf("AppLogger 为 nil 时校验失败：%v", err)
		}

		if err := VerifyUpdatePackage(context.Background(), "", "", "", pkg, "", true); err == nil {
			t.Fatal("requireChecksum=true 时缺少 checksums.txt 应当失败")
		}
	})
}

func TestVerifyUpdatePackageRejectsOversizedVerificationAssetsDuringFetch(t *testing.T) {
	oldKey := ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	t.Cleanup(func() {
		ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	pkgName := "QMediaSync_linux_x86_64.tar.gz"
	archiveContent := []byte("release-archive-bytes")
	sum := sha256.Sum256(archiveContent)
	validChecksums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), pkgName))
	_, _, pubHex := generateTestEd25519Keypair(t)

	assertNoTempVerificationFiles := func(t *testing.T, pkg string) {
		t.Helper()
		for _, suffix := range []string{".checksums", ".checksums.sig"} {
			if _, err := os.Stat(pkg + suffix); !os.IsNotExist(err) {
				t.Fatalf("不应向磁盘落盘临时校验文件 %s（stat err=%v）", pkg+suffix, err)
			}
		}
	}

	t.Run("超限checksums.txt在传输阶段即被拒绝且不落盘", func(t *testing.T) {
		for _, chunked := range []bool{false, true} {
			name := "declared"
			if chunked {
				name = "chunked"
			}
			t.Run(name, func(t *testing.T) {
				ReleaseSigningPublicKeyHex = ""
				pkg := filepath.Join(t.TempDir(), pkgName)
				if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !chunked {
						w.Header().Set("Content-Length", fmt.Sprintf("%d", maxChecksumsFileBytes+1024))
						w.WriteHeader(http.StatusOK)
						return
					}
					w.WriteHeader(http.StatusOK)
					chunk := bytes.Repeat([]byte("a"), 32*1024)
					flusher, _ := w.(http.Flusher)
					for written := int64(0); written < maxChecksumsFileBytes*4; written += int64(len(chunk)) {
						if _, err := w.Write(chunk); err != nil {
							return
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
				}))
				defer srv.Close()

				err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, "", true)
				if err == nil || !strings.Contains(err.Error(), "超出限制") {
					t.Fatalf("超限 checksums.txt 应返回大小超限错误，实际：%v", err)
				}
				assertNoTempVerificationFiles(t, pkg)
			})
		}
	})

	t.Run("超限checksums.txt.sig在传输阶段即被拒绝且不落盘", func(t *testing.T) {
		for _, chunked := range []bool{false, true} {
			name := "declared"
			if chunked {
				name = "chunked"
			}
			t.Run(name, func(t *testing.T) {
				ReleaseSigningPublicKeyHex = pubHex
				pkg := filepath.Join(t.TempDir(), pkgName)
				if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/checksums.txt" {
						_, _ = w.Write(validChecksums)
						return
					}
					if !chunked {
						w.Header().Set("Content-Length", fmt.Sprintf("%d", maxChecksumsSignatureBytes+512))
						w.WriteHeader(http.StatusOK)
						return
					}
					w.WriteHeader(http.StatusOK)
					chunk := bytes.Repeat([]byte("b"), 1024)
					flusher, _ := w.(http.Flusher)
					for written := int64(0); written < maxChecksumsSignatureBytes*8; written += int64(len(chunk)) {
						if _, err := w.Write(chunk); err != nil {
							return
						}
						if flusher != nil {
							flusher.Flush()
						}
					}
				}))
				defer srv.Close()

				err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "", true)
				if err == nil || !strings.Contains(err.Error(), "超出限制") {
					t.Fatalf("超限 checksums.txt.sig 应返回大小超限错误，实际：%v", err)
				}
				assertNoTempVerificationFiles(t, pkg)
			})
		}
	})
}

func TestValidateOfficialReleaseURL(t *testing.T) {
	valid := []string{
		"https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/QMediaSync_linux_x86_64.tar.gz",
		"https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt",
		"https://github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt.sig",
	}
	for _, raw := range valid {
		if err := ValidateOfficialReleaseURL(raw); err != nil {
			t.Fatalf("合法官方地址被拒绝 %q：%v", raw, err)
		}
	}

	invalid := []string{
		"",
		"http://github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt",
		"https://evil.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt",
		"https://github.com/other/QMediaSync/releases/download/v0.16.0/checksums.txt",
		"https://github.com/chen8945/other/releases/download/v0.16.0/checksums.txt",
		"https://github.com/chen8945/QMediaSync/archive/refs/tags/v0.16.0.zip",
		"https://github.com/chen8945/QMediaSync/releases/",
		"https://github.com/chen8945/QMediaSync/releases/../evil",
		"https://github.com/chen8945/QMediaSync/releases/%2e%2e/evil",
		"https://user:pass@github.com/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt",
		"https://github.com:444/chen8945/QMediaSync/releases/download/v0.16.0/checksums.txt",
	}
	for _, raw := range invalid {
		if err := ValidateOfficialReleaseURL(raw); err == nil {
			t.Fatalf("非官方或非法地址应当被拒绝：%q", raw)
		}
	}
}

type updaterRoundTripFunc func(*http.Request) (*http.Response, error)

func (f updaterRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGetReleaseDownloadURLFindsSigAndRejectsUnofficialAssetURL(t *testing.T) {
	oldTransport := http.DefaultTransport
	oldLogger := helpers.AppLogger
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		helpers.AppLogger = oldLogger
		github.UpdateConfig("")
	})
	helpers.AppLogger = nil
	github.GetManager()
	github.UpdateConfig("")

	goarch := runtime.GOARCH
	if goarch == "amd64" {
		goarch = "x86_64"
	}
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	assetName := fmt.Sprintf("QMediaSync_%s_%s%s", runtime.GOOS, goarch, ext)

	t.Run("正常解析下载包与checksums.txt及checksums.txt.sig", func(t *testing.T) {
		github.UpdateConfig("")
		calls := 0
		http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
			}
			body := fmt.Sprintf(`[{
				"tag_name": "v1.2.3",
				"name": "v1.2.3",
				"body": "notes",
				"published_at": "2026-01-01T00:00:00Z",
				"html_url": "https://github.com/chen8945/QMediaSync/releases/tag/v1.2.3",
				"assets": [
					{"name": "%s.sig", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/%s.sig"},
					{"name": "%s", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/%s"},
					{"name": "checksums.txt", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/checksums.txt"},
					{"name": "checksums.txt.sig", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/checksums.txt.sig"}
				]
			}]`, assetName, assetName, assetName, assetName)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})

		u := NewGitHubUpdater("chen8945", "QMediaSync", "v1.0.0")
		downloadURL, checksumURL, info, err := u.GetReleaseDownloadURL("v1.2.3")
		if err != nil {
			t.Fatalf("GetReleaseDownloadURL 失败：%v", err)
		}
		wantDownload := fmt.Sprintf("https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/%s", assetName)
		if downloadURL != wantDownload {
			t.Fatalf("downloadURL = %q，期望 %q", downloadURL, wantDownload)
		}
		if checksumURL != "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/checksums.txt" {
			t.Fatalf("checksumURL = %q", checksumURL)
		}
		if info.ChecksumSigURL != "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/checksums.txt.sig" {
			t.Fatalf("ChecksumSigURL = %q", info.ChecksumSigURL)
		}
	})

	t.Run("拒绝非官方Release资产链接", func(t *testing.T) {
		github.UpdateConfig("")
		calls := 0
		http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
			}
			body := fmt.Sprintf(`[{
				"tag_name": "v1.2.3",
				"assets": [
					{"name": "%s", "browser_download_url": "https://attacker.example.com/%s"},
					{"name": "checksums.txt", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v1.2.3/checksums.txt"}
				]
			}]`, assetName, assetName)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})

		u := NewGitHubUpdater("chen8945", "QMediaSync", "v1.0.0")
		if _, _, _, err := u.GetReleaseDownloadURL("v1.2.3"); err == nil {
			t.Fatal("非官方资产 URL 应当被拒绝")
		}
	})
}

func writeUpdaterTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readUpdaterTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", path, err)
	}
	return string(content)
}

func TestInstallReleaseFilesAtomicReplaceAndRollback(t *testing.T) {
	t.Run("成功原子替换并备份旧版本", func(t *testing.T) {
		root, src := t.TempDir(), t.TempDir()
		writeUpdaterTestFile(t, filepath.Join(root, "QMediaSync"), "old-binary")
		writeUpdaterTestFile(t, filepath.Join(root, "web_statics", "index.html"), "old-web")
		writeUpdaterTestFile(t, filepath.Join(src, "QMediaSync"), "new-binary")
		writeUpdaterTestFile(t, filepath.Join(src, "web_statics", "index.html"), "new-web")

		if err := InstallReleaseFiles(src, root, "QMediaSync"); err != nil {
			t.Fatalf("InstallReleaseFiles 失败：%v", err)
		}
		if got := readUpdaterTestFile(t, filepath.Join(root, "QMediaSync")); got != "new-binary" {
			t.Fatalf("binary = %q", got)
		}
		if got := readUpdaterTestFile(t, filepath.Join(root, "web_statics", "index.html")); got != "new-web" {
			t.Fatalf("web = %q", got)
		}
		if got := readUpdaterTestFile(t, filepath.Join(root, "old", "QMediaSync")); got != "old-binary" {
			t.Fatalf("backup binary = %q", got)
		}
		if got := readUpdaterTestFile(t, filepath.Join(root, "old", "web_statics", "index.html")); got != "old-web" {
			t.Fatalf("backup web = %q", got)
		}
	})

	for _, tc := range []struct {
		name       string
		withoutWeb bool
		failTarget string
		binaryName string
	}{
		{name: "更新包不完整", withoutWeb: true},
		{name: "替换中途失败", failTarget: "web_statics"},
		{name: "备份旧文件失败", failTarget: "old/web_statics"},
		{name: "换入新程序失败", failTarget: "QMediaSync"},
		{name: "Windows 替换中途失败", failTarget: "web_statics", binaryName: "QMediaSync.exe"},
		{name: "Windows 换入新程序失败", failTarget: "QMediaSync.exe", binaryName: "QMediaSync.exe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, src := t.TempDir(), t.TempDir()
			if tc.binaryName == "" {
				tc.binaryName = "QMediaSync"
			}
			writeUpdaterTestFile(t, filepath.Join(root, tc.binaryName), "old-binary")
			writeUpdaterTestFile(t, filepath.Join(root, "web_statics", "index.html"), "old-web")
			writeUpdaterTestFile(t, filepath.Join(src, tc.binaryName), "new-binary")
			if !tc.withoutWeb {
				writeUpdaterTestFile(t, filepath.Join(src, "web_statics", "index.html"), "new-web")
			}
			if tc.failTarget != "" {
				oldRename := renameInstallPath
				t.Cleanup(func() { renameInstallPath = oldRename })
				renameInstallPath = func(from, to string) error {
					if to == filepath.Join(root, tc.failTarget) {
						return errors.New("injected rename failure")
					}
					return os.Rename(from, to)
				}
			}

			if err := InstallReleaseFiles(src, root, tc.binaryName); err == nil {
				t.Fatal("安装失败时必须返回错误")
			}

			if got := readUpdaterTestFile(t, filepath.Join(root, tc.binaryName)); got != "old-binary" {
				t.Fatalf("%s = %q，期望恢复旧版本", tc.binaryName, got)
			}
			if got := readUpdaterTestFile(t, filepath.Join(root, "web_statics", "index.html")); got != "old-web" {
				t.Fatalf("web_statics/index.html = %q，期望恢复旧版本", got)
			}
		})
	}
}

func TestSplitAPIMetadataAndDownloadMirrorWithEd25519Verification(t *testing.T) {
	oldTransport := http.DefaultTransport
	oldLogger := helpers.AppLogger
	oldKey := ReleaseSigningPublicKeyHex
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		helpers.AppLogger = oldLogger
		ReleaseSigningPublicKeyHex = oldKey
		github.UpdateNetworkConfig("", "")
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	goarch := runtime.GOARCH
	if goarch == "amd64" {
		goarch = "x86_64"
	}
	ext := ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	assetName := fmt.Sprintf("QMediaSync_%s_%s%s", runtime.GOOS, goarch, ext)
	archiveBytes := []byte("signed-release-archive-payload")
	sum := sha256.Sum256(archiveBytes)
	checksumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName))
	_, priv, pubHex := generateTestEd25519Keypair(t)
	sigBody := ed25519.Sign(priv, checksumsBody)
	ReleaseSigningPublicKeyHex = pubHex

	var mirrorAPIRejects, mirrorDownloadHits int
	customMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "api.github.com") {
			mirrorAPIRejects++
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mirrorDownloadHits++
		switch {
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/"+assetName):
			_, _ = w.Write(archiveBytes)
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt"):
			_, _ = w.Write(checksumsBody)
		case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt.sig"):
			_, _ = w.Write(sigBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer customMirror.Close()

	releaseJSON := fmt.Sprintf(`[{
		"tag_name": "v2.0.0",
		"name": "v2.0.0",
		"body": "notes",
		"published_at": "2026-06-01T00:00:00Z",
		"html_url": "https://github.com/chen8945/QMediaSync/releases/tag/v2.0.0",
		"assets": [
			{"name": %q, "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/%s"},
			{"name": "checksums.txt", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt"},
			{"name": "checksums.txt.sig", "browser_download_url": "https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt.sig"}
		]
	}]`, assetName, assetName)

	http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "api.github.com":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(releaseJSON)),
				Request:    req,
			}, nil
		case "github.com":
			return nil, errors.New("direct github download blocked")
		default:
			return oldTransport.RoundTrip(req)
		}
	})

	github.GetManager()
	github.UpdateNetworkConfig("", customMirror.URL)

	u := NewGitHubUpdater("chen8945", "QMediaSync", "v1.0.0")
	downloadURL, checksumURL, info, err := u.GetReleaseDownloadURL("v2.0.0")
	if err != nil {
		t.Fatalf("GetReleaseDownloadURL 失败：%v", err)
	}
	if mirrorAPIRejects != 0 {
		t.Fatalf("直连 api.github.com 可用时不应命中自定义镜像 API，实际 %d 次", mirrorAPIRejects)
	}

	dst := filepath.Join(t.TempDir(), assetName)
	var reportedBytes int64
	if err := DownloadReleaseAsset(t.Context(), downloadURL, dst, "", func(bytesRead, totalBytes int64) {
		reportedBytes = bytesRead
	}); err != nil {
		t.Fatalf("DownloadReleaseAsset 失败：%v", err)
	}
	if reportedBytes != int64(len(archiveBytes)) {
		t.Fatalf("进度回调已读字节 = %d，期望 %d", reportedBytes, len(archiveBytes))
	}

	if err := VerifyUpdatePackageWithDownloadClient(t.Context(), checksumURL, info.ChecksumSigURL, dst, "", true); err != nil {
		t.Fatalf("VerifyUpdatePackageWithDownloadClient 验签与校验失败：%v", err)
	}
	if mirrorDownloadHits < 4 {
		t.Fatalf("探测+安装包+校验文件+签名文件均应经自定义镜像，实际命中 %d 次", mirrorDownloadHits)
	}

	// 非官方地址必须被拒绝。
	if err := DownloadReleaseAsset(t.Context(), "https://evil.example.com/pkg.tar.gz", dst, "", nil); err == nil {
		t.Fatal("非官方下载地址必须被拒绝")
	}
	if err := VerifyUpdatePackageWithDownloadClient(t.Context(), "https://evil.example.com/checksums.txt", info.ChecksumSigURL, dst, "", true); err == nil {
		t.Fatal("非官方校验文件地址必须被拒绝")
	}
}
