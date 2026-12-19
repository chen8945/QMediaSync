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
	"time"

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

func TestVerifyUpdatePackageMandatorySignatureAndChecksums(t *testing.T) {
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

	t.Run("配置公钥时验签与SHA-256均通过且nil日志不panic", func(t *testing.T) {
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

		helpers.AppLogger = nil
		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); err != nil {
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

		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); err == nil {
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

		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); err == nil {
			t.Fatal("SHA-256 不匹配的更新包必须被拒绝")
		}
	})

	t.Run("前置校验顺序：公钥优先于校验和优先于签名且不发请求", func(t *testing.T) {
		pkg := filepath.Join(t.TempDir(), pkgName)
		if err := os.WriteFile(pkg, archiveContent, 0600); err != nil {
			t.Fatal(err)
		}
		httpCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCalled = true
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		helpers.AppLogger = nil
		for _, emptyKey := range []string{"", "   \t\n"} {
			ReleaseSigningPublicKeyHex = emptyKey
			if err := VerifyUpdatePackage(context.Background(), "", "", "", pkg, ""); !errors.Is(err, ErrSigningKeyMissing) {
				t.Fatalf("pubKey=%q 且缺校验/签名时期望 ErrSigningKeyMissing，实际：%v", emptyKey, err)
			}
			if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, ""); !errors.Is(err, ErrSigningKeyMissing) {
				t.Fatalf("pubKey=%q 时期望 ErrSigningKeyMissing，实际：%v", emptyKey, err)
			}
		}

		ReleaseSigningPublicKeyHex = pubHex
		if err := VerifyUpdatePackage(context.Background(), "", "", "", pkg, ""); !errors.Is(err, ErrChecksumMissing) {
			t.Fatalf("缺 checksums.txt 与签名时期望 ErrChecksumMissing，实际：%v", err)
		}
		if err := VerifyUpdatePackage(context.Background(), "", "", srv.URL+"/checksums.txt.sig", pkg, ""); !errors.Is(err, ErrChecksumMissing) {
			t.Fatalf("缺 checksums.txt 时期望 ErrChecksumMissing，实际：%v", err)
		}
		if err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", "", pkg, ""); !errors.Is(err, ErrSignatureMissing) {
			t.Fatalf("缺 checksums.txt.sig 时期望 ErrSignatureMissing，实际：%v", err)
		}
		if httpCalled {
			t.Fatal("前置条件缺失时不应发起任何 HTTP 请求")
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
				ReleaseSigningPublicKeyHex = pubHex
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

				err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "")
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

				err := VerifyUpdatePackage(context.Background(), "", srv.URL+"/checksums.txt", srv.URL+"/checksums.txt.sig", pkg, "")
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
		github.UpdateNetworkConfig("", "")
	})
	helpers.AppLogger = nil
	github.UpdateNetworkConfig("", "")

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
		github.UpdateNetworkConfig("", "")
		http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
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
		github.UpdateNetworkConfig("", "")
		http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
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

	if err := VerifyUpdatePackageWithDownloadClient(t.Context(), checksumURL, info.ChecksumSigURL, dst, ""); err != nil {
		t.Fatalf("VerifyUpdatePackageWithDownloadClient 验签与校验失败：%v", err)
	}
	if mirrorDownloadHits != 3 {
		t.Fatalf("安装包+校验文件+签名文件均应经自定义镜像（零多余预探测），实际命中 %d 次", mirrorDownloadHits)
	}

	// 非官方地址必须被拒绝。
	if err := DownloadReleaseAsset(t.Context(), "https://evil.example.com/pkg.tar.gz", dst, "", nil); err == nil {
		t.Fatal("非官方下载地址必须被拒绝")
	}
	if err := VerifyUpdatePackageWithDownloadClient(t.Context(), "https://evil.example.com/checksums.txt", info.ChecksumSigURL, dst, ""); err == nil {
		t.Fatal("非官方校验文件地址必须被拒绝")
	}
}

func TestVerifyUpdatePackageWithClientEnforcementAndPinnedChannel(t *testing.T) {
	oldKey := ReleaseSigningPublicKeyHex
	oldLogger := helpers.AppLogger
	oldTransport := http.DefaultTransport
	t.Cleanup(func() {
		ReleaseSigningPublicKeyHex = oldKey
		helpers.AppLogger = oldLogger
		http.DefaultTransport = oldTransport
		github.UpdateNetworkConfig("", "")
	})

	pkgName := "QMediaSync_linux_x86_64.tar.gz"
	archiveBytes := []byte("mirror-verified-payload")
	sum := sha256.Sum256(archiveBytes)
	checksumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), pkgName))
	_, priv, pubHex := generateTestEd25519Keypair(t)
	sigBody := ed25519.Sign(priv, checksumsBody)

	pkg := filepath.Join(t.TempDir(), pkgName)
	if err := os.WriteFile(pkg, archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("无嵌入公钥或缺失校验与签名URL时直接拒绝且不发网络请求", func(t *testing.T) {
		helpers.AppLogger = nil
		httpCalled := false
		client := &http.Client{
			Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				httpCalled = true
				return nil, errors.New("unexpected http call")
			}),
		}
		http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			httpCalled = true
			return nil, errors.New("unexpected probe call")
		})
		github.UpdateNetworkConfig("", "")

		for _, emptyKey := range []string{"", "   \t\n"} {
			ReleaseSigningPublicKeyHex = emptyKey
			if err := VerifyUpdatePackageWithClient(t.Context(), client, testOfficialChecksumURL, testOfficialChecksumSigURL, pkg, ""); !errors.Is(err, ErrSigningKeyMissing) {
				t.Fatalf("pubKey=%q 时期望 ErrSigningKeyMissing，实际：%v", emptyKey, err)
			}
			if err := VerifyUpdatePackageWithDownloadClient(t.Context(), testOfficialChecksumURL, testOfficialChecksumSigURL, pkg, ""); !errors.Is(err, ErrSigningKeyMissing) {
				t.Fatalf("client=nil 且 pubKey=%q 时期望 ErrSigningKeyMissing，实际：%v", emptyKey, err)
			}
		}

		ReleaseSigningPublicKeyHex = pubHex
		if err := VerifyUpdatePackageWithClient(t.Context(), client, "", testOfficialChecksumSigURL, pkg, ""); !errors.Is(err, ErrChecksumMissing) {
			t.Fatalf("缺 checksumURL 期望 ErrChecksumMissing，实际：%v", err)
		}
		if err := VerifyUpdatePackageWithDownloadClient(t.Context(), "", testOfficialChecksumSigURL, pkg, ""); !errors.Is(err, ErrChecksumMissing) {
			t.Fatalf("client=nil 缺 checksumURL 期望 ErrChecksumMissing，实际：%v", err)
		}
		if err := VerifyUpdatePackageWithClient(t.Context(), client, testOfficialChecksumURL, "", pkg, ""); !errors.Is(err, ErrSignatureMissing) {
			t.Fatalf("缺 checksumSigURL 期望 ErrSignatureMissing，实际：%v", err)
		}
		if err := VerifyUpdatePackageWithDownloadClient(t.Context(), testOfficialChecksumURL, "", pkg, ""); !errors.Is(err, ErrSignatureMissing) {
			t.Fatalf("client=nil 缺 checksumSigURL 期望 ErrSignatureMissing，实际：%v", err)
		}
		if httpCalled {
			t.Fatal("前置条件缺失拒绝校验前不应发起任何 HTTP 或通道探测请求")
		}
	})

	t.Run("嵌入公钥且客户端合法时验签与SHA-256通过且nil日志不panic", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		helpers.AppLogger = nil
		client := &http.Client{
			Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case testOfficialChecksumURL:
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(checksumsBody)), Request: req}, nil
				case testOfficialChecksumSigURL:
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(sigBody)), Request: req}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				}
			}),
		}
		if err := VerifyUpdatePackageWithClient(t.Context(), client, testOfficialChecksumURL, testOfficialChecksumSigURL, pkg, ""); err != nil {
			t.Fatalf("合法签名与校验和应当通过：%v", err)
		}
	})

	t.Run("VerifyUpdatePackageWithDownloadClient一次性钉死下载通道防止跨通道漂移", func(t *testing.T) {
		ReleaseSigningPublicKeyHex = pubHex
		helpers.AppLogger = nil
		http.DefaultTransport = oldTransport

		var (
			mirror1Probes int
			mirror1Assets int
			mirror2Hits   int
		)
		mirror2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mirror2Hits++
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer mirror2.Close()

		mirror1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/latest/download/checksums.txt"):
				mirror1Probes++
				w.WriteHeader(http.StatusOK)
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt"):
				mirror1Assets++
				// 模拟拉取 checksums.txt 后全局通道配置切换/缓存过期，后续拉取 .sig 仍必须复用已钉死的通道客户端。
				github.UpdateNetworkConfig("", mirror2.URL)
				_, _ = w.Write(checksumsBody)
			case strings.HasSuffix(r.URL.Path, "/https://github.com/chen8945/QMediaSync/releases/download/v2.0.0/checksums.txt.sig"):
				mirror1Assets++
				_, _ = w.Write(sigBody)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer mirror1.Close()

		github.GetManager()
		github.UpdateNetworkConfig("", mirror1.URL)

		if err := VerifyUpdatePackageWithDownloadClient(t.Context(), testOfficialChecksumURL, testOfficialChecksumSigURL, pkg, ""); err != nil {
			t.Fatalf("固定通道验签失败：%v", err)
		}
		if mirror1Probes != 0 || mirror1Assets != 2 || mirror2Hits != 0 {
			t.Fatalf("校验与签名必须复用同一固定通道且零多余预探测：mirror1Probes=%d mirror1Assets=%d mirror2Hits=%d", mirror1Probes, mirror1Assets, mirror2Hits)
		}
	})
}

func TestUpdaterReleaseJSONAndArchiveSizeCaps(t *testing.T) {
	oldTransport := http.DefaultTransport
	oldLogger := helpers.AppLogger
	oldJSONLimit := maxReleaseJSONBytes
	oldArchiveLimit := maxReleaseArchiveBytes
	t.Cleanup(func() {
		http.DefaultTransport = oldTransport
		helpers.AppLogger = oldLogger
		maxReleaseJSONBytes = oldJSONLimit
		maxReleaseArchiveBytes = oldArchiveLimit
		github.UpdateNetworkConfig("", "")
	})
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}

	t.Run("release_json_cap", func(t *testing.T) {
		validPayload := `[{"tag_name":"v1.0.0"}]`
		maxReleaseJSONBytes = int64(len(validPayload))

		for _, tc := range []struct {
			name          string
			body          string
			contentLength int64
			wantErr       bool
		}{
			{name: "exact_cap_passes", body: validPayload, contentLength: int64(len(validPayload)), wantErr: false},
			{name: "declared_oversize_rejected", body: validPayload + " ", contentLength: int64(len(validPayload)) + 1, wantErr: true},
			{name: "chunked_oversize_rejected", body: validPayload + " ", contentLength: -1, wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				github.UpdateNetworkConfig("", "")
				http.DefaultTransport = updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        make(http.Header),
						ContentLength: tc.contentLength,
						Body:          io.NopCloser(strings.NewReader(tc.body)),
						Request:       req,
					}, nil
				})

				u := NewGitHubUpdater("chen8945", "QMediaSync", "v0.9.0")
				releases, err := u.getReleasesContext(t.Context())
				if (err != nil) != tc.wantErr {
					t.Fatalf("getReleasesContext() err = %v, wantErr = %v", err, tc.wantErr)
				}
				if tc.wantErr {
					if !strings.Contains(err.Error(), "超出限制") {
						t.Fatalf("oversize JSON error = %v, want size-limit error", err)
					}
				} else if len(releases) != 1 || releases[0].TagName != "v1.0.0" {
					t.Fatalf("releases = %+v", releases)
				}
			})
		}
	})

	t.Run("release_archive_cap", func(t *testing.T) {
		const archiveURL = "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz"
		maxReleaseArchiveBytes = 64

		for _, tc := range []struct {
			name          string
			payloadLen    int
			contentLength int64
			wantErr       bool
		}{
			{name: "exact_cap_passes", payloadLen: 64, contentLength: 64, wantErr: false},
			{name: "declared_oversize_rejected", payloadLen: 65, contentLength: 65, wantErr: true},
			{name: "chunked_oversize_rejected", payloadLen: 65, contentLength: -1, wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				payload := bytes.Repeat([]byte("A"), tc.payloadLen)
				client := &http.Client{
					Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode:    http.StatusOK,
							Header:        make(http.Header),
							ContentLength: tc.contentLength,
							Body:          io.NopCloser(bytes.NewReader(payload)),
							Request:       req,
						}, nil
					}),
				}

				dst := filepath.Join(t.TempDir(), "QMediaSync_linux_x86_64.tar.gz")
				err := DownloadReleaseAssetWithClient(t.Context(), client, archiveURL, dst, "", nil)
				if (err != nil) != tc.wantErr {
					t.Fatalf("DownloadReleaseAssetWithClient() err = %v, wantErr = %v", err, tc.wantErr)
				}
				if tc.wantErr {
					if !strings.Contains(err.Error(), "超出限制") {
						t.Fatalf("oversize archive error = %v, want size-limit error", err)
					}
					if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
						t.Fatalf("超限失败后不应保留部分更新包文件，stat err=%v", statErr)
					}
				} else {
					got, rerr := os.ReadFile(dst)
					if rerr != nil || !bytes.Equal(got, payload) {
						t.Fatalf("archive mismatch: len=%d err=%v", len(got), rerr)
					}
				}
			})
		}
	})
}

func TestDownloadReleaseAssetIdleTimeoutAndProgressReset(t *testing.T) {
	const archiveURL = "https://github.com/chen8945/QMediaSync/releases/download/v1.0.0/QMediaSync_linux_x86_64.tar.gz"
	oldIdle := downloadIdleTimeout
	downloadIdleTimeout = 80 * time.Millisecond
	t.Cleanup(func() { downloadIdleTimeout = oldIdle })

	t.Run("响应体长期无字节进展时触发空闲超时并清理临时文件", func(t *testing.T) {
		client := &http.Client{
			Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					_, _ = pw.Write([]byte("head"))
					<-req.Context().Done()
					_ = pw.CloseWithError(req.Context().Err())
				}()
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: -1,
					Body:          pr,
					Request:       req,
				}, nil
			}),
		}

		dst := filepath.Join(t.TempDir(), "QMediaSync_linux_x86_64.tar.gz")
		err := DownloadReleaseAssetWithClient(t.Context(), client, archiveURL, dst, "", nil)
		if err == nil || !strings.Contains(err.Error(), "下载更新包超时") {
			t.Fatalf("停滞响应体应触发无进展超时，实际：%v", err)
		}
		if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
			t.Fatalf("超时失败后不应残留临时更新包文件，statErr=%v", statErr)
		}
	})

	t.Run("慢速但持续收到数据时不断重置空闲计时器直至完成", func(t *testing.T) {
		client := &http.Client{
			Transport: updaterRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				pr, pw := io.Pipe()
				go func() {
					defer pw.Close()
					for range 4 {
						if _, err := pw.Write([]byte("chunk-")); err != nil {
							return
						}
						select {
						case <-req.Context().Done():
							_ = pw.CloseWithError(req.Context().Err())
							return
						case <-time.After(35 * time.Millisecond):
						}
					}
				}()
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        make(http.Header),
					ContentLength: -1,
					Body:          pr,
					Request:       req,
				}, nil
			}),
		}

		dst := filepath.Join(t.TempDir(), "QMediaSync_linux_x86_64.tar.gz")
		if err := DownloadReleaseAssetWithClient(t.Context(), client, archiveURL, dst, "", nil); err != nil {
			t.Fatalf("持续收到数据的慢速下载不应被误杀：%v", err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != "chunk-chunk-chunk-chunk-" {
			t.Fatalf("下载内容 = %q, err=%v", got, err)
		}
	})
}
