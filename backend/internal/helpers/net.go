package helpers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MaxDownloadFileBytes 是未知文件大小时元数据与图片流式下载的默认字节上限（100 MiB）。
	MaxDownloadFileBytes int64 = 100 * 1024 * 1024
	// MaxReadFromURLBytes 是 ReadFromUrl / ReadFromUrlContext 读入内存的默认字节上限（16 MiB）。
	MaxReadFromURLBytes int64 = 16 * 1024 * 1024

	maxHTTPDownloadRedirects     = 10
	defaultReadFromURLTimeout    = 60 * time.Second
	defaultDownloadStreamTimeout = 300 * time.Second
)

var (
	maxDownloadFileBytes = MaxDownloadFileBytes // 元数据与图片下载上限（100 MiB，允许测试覆写）
	maxReadFromURLBytes  = MaxReadFromURLBytes  // ReadFromUrl 内存读取上限（16 MiB，允许测试覆写）

	// directHTTPTransport 是模块级共享直连传输池：
	// 显式置 Proxy: nil 隔离进程 HTTP_PROXY/HTTPS_PROXY，确保网盘与元数据直连下载不被环境代理劫持，
	// 同时在直连读取与流式下载之间复用连接池并使用一致的 ResponseHeaderTimeout。
	directHTTPTransport = &http.Transport{
		Proxy:                 nil,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		ForceAttemptHTTP2:     true,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
)

// URLFileName 提取 URL 最后一个路径段的文件名，仅用于展示，不修改原链接。
func URLFileName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Path == "" || strings.HasSuffix(u.EscapedPath(), "/") {
		return ""
	}
	name, err := url.PathUnescape(path.Base(u.EscapedPath()))
	if err != nil {
		return ""
	}
	return name
}

// URLRequestErrorForLog 去掉请求错误中的 URL，避免解析异常回显地址及凭据。
func URLRequestErrorForLog(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}
	// net/http 的 Location 解析错误会嵌入完整地址，包括 //host 形式。
	if err != nil && (strings.HasPrefix(err.Error(), "failed to parse Location header") || strings.Contains(err.Error(), "://")) {
		return errors.New("HTTP 请求或跳转响应无法解析")
	}
	return err
}

// sanitizeURLForLog 去掉 URL 中的凭据、查询参数与片段，仅保留 scheme://host/path。
func sanitizeURLForLog(u *url.URL) string {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return "<url>"
	}
	clean := &url.URL{
		Scheme: u.Scheme,
		Host:   u.Host,
		Path:   u.Path,
	}
	return RedactSensitiveLog(clean.String())
}

func sanitizeRawURLForLog(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "<url>"
	}
	return sanitizeURLForLog(parsed)
}

func sanitizeNetError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	return SafeLogError(URLRequestErrorForLog(err), secrets...)
}

func downloadLogSecrets(proxyURL, targetURL string) []string {
	var parsedProxy *url.URL
	if proxyURL != "" {
		parsedProxy, _ = url.Parse(proxyURL)
	}
	secrets := proxyLogSecrets(proxyURL, parsedProxy)
	if targetURL != "" {
		secrets = append(secrets, targetURL)
	}
	return secrets
}

func boundedReadLimit(limit int64) int64 {
	if limit == math.MaxInt64 {
		return math.MaxInt64
	}
	return limit + 1
}

type boundedStreamReader struct {
	limited   io.Reader
	limit     int64
	readBytes int64
	exceeded  bool
	safeURL   string
}

func (r *boundedStreamReader) exceedErr() error {
	return fmt.Errorf("下载 %s 失败：文件大小超出限制（上限 %s）", r.safeURL, FormatBytes(r.limit))
}

func (r *boundedStreamReader) Read(p []byte) (int, error) {
	if r.exceeded {
		return 0, r.exceedErr()
	}
	n, err := r.limited.Read(p)
	if n > 0 {
		r.readBytes += int64(n)
		if r.readBytes > r.limit {
			r.exceeded = true
			if AppLogger != nil {
				AppLogger.Errorf("[下载] %s 响应体超过大小上限（%s）", r.safeURL, FormatBytes(r.limit))
			}
			return 0, r.exceedErr()
		}
	}
	return n, err
}

func doDownloadRequest(ctx context.Context, proxyURL, targetURL, userAgent string, timeout time.Duration) (*http.Response, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	safeURL := sanitizeRawURLForLog(targetURL)
	secrets := downloadLogSecrets(proxyURL, targetURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		safeErr := sanitizeNetError(err, secrets...)
		if AppLogger != nil {
			AppLogger.Errorf("[下载] 创建 %s 的 HTTP 请求失败：%s", safeURL, safeErr)
		}
		return nil, nil, fmt.Errorf("创建 %s 的 HTTP 请求失败：%s", safeURL, safeErr)
	}
	req.Header.Set("User-Agent", userAgent)

	transport := directHTTPTransport
	cleanup := func() {}
	if proxyURL != "" {
		// 若配置了代理且无效，GetProxyTransport 会拒绝退化为直连。
		privateTransport, terr := GetProxyTransport(proxyURL)
		if terr != nil {
			return nil, nil, fmt.Errorf("创建 %s 的代理传输失败：%w", safeURL, terr)
		}
		transport = privateTransport
		cleanup = privateTransport.CloseIdleConnections
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(redirectReq *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPDownloadRedirects {
				return fmt.Errorf("重定向次数超过上限（%d 次）", maxHTTPDownloadRedirects)
			}
			if redirectReq.Response != nil {
				switch redirectReq.Response.StatusCode {
				case http.StatusMovedPermanently,
					http.StatusFound,
					http.StatusSeeOther,
					http.StatusTemporaryRedirect,
					http.StatusPermanentRedirect:
				default:
					return fmt.Errorf("不支持的重定向状态码：%d", redirectReq.Response.StatusCode)
				}
			}
			redirectReq.Header.Set("User-Agent", userAgent)
			if AppLogger != nil && len(via) > 0 {
				statusCode := 0
				if redirectReq.Response != nil {
					statusCode = redirectReq.Response.StatusCode
				}
				AppLogger.Debugf("[下载] 跟随 %d 重定向：%s -> %s", statusCode, sanitizeURLForLog(via[len(via)-1].URL), sanitizeURLForLog(redirectReq.URL))
			}
			return nil
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		cleanup()
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			if AppLogger != nil {
				AppLogger.Debugf("[下载] 发送 %s 的 HTTP 请求已取消：%v", safeURL, ctxErr)
			}
			return nil, nil, fmt.Errorf("发送 %s 的 HTTP 请求失败：%w", safeURL, ctxErr)
		}
		safeErr := sanitizeNetError(err, secrets...)
		if AppLogger != nil {
			AppLogger.Errorf("[下载] 发送 %s 的 HTTP 请求失败：%s", safeURL, safeErr)
		}
		return nil, nil, fmt.Errorf("发送 %s 的 HTTP 请求失败：%s", safeURL, safeErr)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cleanup()
		if AppLogger != nil {
			AppLogger.Errorf("[下载] 下载 %s 失败，HTTP 状态码：%d", safeURL, resp.StatusCode)
		}
		return nil, nil, fmt.Errorf("下载 %s 失败，HTTP 状态码：%d", safeURL, resp.StatusCode)
	}

	return resp, cleanup, nil
}

// 获取本机网卡 IP
func GetLocalIP() (ipv4 string, err error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return
	}
	// 取第一个非 lo 的网卡 IP
	for _, addr := range addrs {
		ipNet, isIpNet := addr.(*net.IPNet)
		if isIpNet && !ipNet.IP.IsLoopback() {
			if ipNet.IP.To4() != nil {
				ipv4 = ipNet.IP.String()
				return
			}
		}
	}
	return
}

// ReadFromUrlContext 通过共享直连传输（Proxy: nil）打开 URL 并有界读取响应内容（默认上限 16 MiB）。
func ReadFromUrlContext(ctx context.Context, targetURL string, userAgent string) ([]byte, error) {
	safeURL := sanitizeRawURLForLog(targetURL)
	resp, cleanup, err := doDownloadRequest(ctx, "", targetURL, userAgent, defaultReadFromURLTimeout)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	defer resp.Body.Close()

	limit := maxReadFromURLBytes
	if resp.ContentLength > limit {
		if AppLogger != nil {
			AppLogger.Errorf("[下载] %s 响应体超过大小上限（%s）", safeURL, FormatBytesExceed(resp.ContentLength, limit))
		}
		return nil, fmt.Errorf("读取 %s 的 HTTP 响应失败：文件大小超出限制（上限 %s）", safeURL, FormatBytes(limit))
	}

	content, err := io.ReadAll(io.LimitReader(resp.Body, boundedReadLimit(limit)))
	if err != nil {
		safeErr := sanitizeNetError(err, targetURL)
		if AppLogger != nil {
			AppLogger.Errorf("[下载] 读取 %s 的 HTTP 响应失败：%s", safeURL, safeErr)
		}
		return nil, fmt.Errorf("读取 %s 的 HTTP 响应失败：%s", safeURL, safeErr)
	}
	if int64(len(content)) > limit {
		if AppLogger != nil {
			AppLogger.Errorf("[下载] %s 响应体超过大小上限（%s）", safeURL, FormatBytes(limit))
		}
		return nil, fmt.Errorf("读取 %s 的 HTTP 响应失败：文件大小超出限制（上限 %s）", safeURL, FormatBytes(limit))
	}
	return content, nil
}

// ReadFromUrl 打开 URL 并读取内容，委托给 ReadFromUrlContext(context.Background(), ...)。
func ReadFromUrl(targetUrl string, userAgent string) (content []byte, err error) {
	return ReadFromUrlContext(context.Background(), targetUrl, userAgent)
}

// DownloadFileWithProxy 通过可选出站代理以流式缓冲写入文件，保留媒体目录/文件 0777 权限。
func DownloadFileWithProxy(ctx context.Context, proxyURL, targetUrl, filePath, userAgent string) error {
	safeURL := sanitizeRawURLForLog(targetUrl)
	secrets := downloadLogSecrets(proxyURL, targetUrl)
	return downloadFileResponseWithProxy(ctx, proxyURL, targetUrl, userAgent, -1, func(reader io.Reader) error {
		dir := filepath.Dir(filePath)
		if dir != "." && dir != "" {
			if err := CreateDirWithPerm(dir, 0777); err != nil {
				if AppLogger != nil {
					AppLogger.Errorf("[下载] 创建目录 %s 失败：%v", dir, err)
				}
				return fmt.Errorf("创建目录失败：%v", err)
			}
		} else {
			dir = "."
		}
		tmpFile, err := os.CreateTemp(dir, ".qms-download-*")
		if err != nil {
			if AppLogger != nil {
				AppLogger.Errorf("[下载] 创建临时文件失败：%v", err)
			}
			return fmt.Errorf("写入 %s 失败：%v", filePath, err)
		}
		tmpPath := tmpFile.Name()
		cleanupTemp := true
		defer func() {
			if cleanupTemp {
				_ = os.Remove(tmpPath)
			}
		}()

		buf := make([]byte, 32*1024)
		if _, copyErr := io.CopyBuffer(tmpFile, reader, buf); copyErr != nil {
			_ = tmpFile.Close()
			if bounded, ok := reader.(*boundedStreamReader); ok && bounded.exceeded {
				return copyErr
			}
			safeErr := sanitizeNetError(copyErr, secrets...)
			if AppLogger != nil {
				AppLogger.Errorf("[下载] 读取 %s 的 HTTP 响应失败：%s", safeURL, safeErr)
			}
			return fmt.Errorf("读取 %s 的 HTTP 响应失败：%s", safeURL, safeErr)
		}
		if err := tmpFile.Chmod(0777); err != nil {
			_ = tmpFile.Close()
			if AppLogger != nil {
				AppLogger.Errorf("[下载] 设置临时文件权限失败：%v", err)
			}
			return fmt.Errorf("写入 %s 失败：%v", filePath, err)
		}
		if err := tmpFile.Close(); err != nil {
			if AppLogger != nil {
				AppLogger.Errorf("[下载] 关闭临时文件失败：%v", err)
			}
			return fmt.Errorf("写入 %s 失败：%v", filePath, err)
		}
		if err := os.Rename(tmpPath, filePath); err != nil {
			if AppLogger != nil {
				AppLogger.Errorf("[下载] 写入 %s 失败：%v", filePath, err)
			}
			return fmt.Errorf("写入 %s 失败：%v", filePath, err)
		}
		cleanupTemp = false
		_ = os.Chmod(filepath.Dir(filePath), 0777)
		_ = os.Chmod(filePath, 0777)
		if AppLogger != nil {
			AppLogger.Infof("[下载] %s => %s 成功", safeURL, filePath)
		}
		return nil
	})
}

// DownloadFileStreamWithLimitContext 通过共享直连传输（Proxy: nil）下载响应流，
// 并以 maxBytes 约束读取上限后交给 consume 处理：
// maxBytes >= 0 时最多读取 maxBytes+1 字节，超限即中止并报错；
// maxBytes < 0 时回退使用默认上限（MaxDownloadFileBytes）。
func DownloadFileStreamWithLimitContext(ctx context.Context, targetURL, userAgent string, maxBytes int64, consume func(io.Reader) error) error {
	return downloadFileResponseWithProxy(ctx, "", targetURL, userAgent, maxBytes, consume)
}

// DownloadFileStreamContext 保留下载请求与重定向规则，按默认上限将响应流交给 consume 处理。
func DownloadFileStreamContext(ctx context.Context, targetURL, userAgent string, consume func(io.Reader) error) error {
	return DownloadFileStreamWithLimitContext(ctx, targetURL, userAgent, -1, consume)
}

func downloadFileResponseWithProxy(ctx context.Context, proxyURL, targetUrl, userAgent string, maxBytes int64, consume func(io.Reader) error) error {
	if consume == nil {
		return errors.New("下载流消费函数不能为空")
	}
	safeURL := sanitizeRawURLForLog(targetUrl)
	resp, cleanup, err := doDownloadRequest(ctx, proxyURL, targetUrl, userAgent, defaultDownloadStreamTimeout)
	if err != nil {
		return err
	}
	defer cleanup()
	defer resp.Body.Close()

	limit := maxBytes
	if limit < 0 {
		limit = maxDownloadFileBytes
	}
	if resp.ContentLength > limit {
		if AppLogger != nil {
			AppLogger.Errorf("[下载] %s 响应体超过大小上限（%s）", safeURL, FormatBytesExceed(resp.ContentLength, limit))
		}
		return fmt.Errorf("下载 %s 失败：文件大小超出限制（上限 %s）", safeURL, FormatBytes(limit))
	}

	reader := &boundedStreamReader{
		limited: io.LimitReader(resp.Body, boundedReadLimit(limit)),
		limit:   limit,
		safeURL: safeURL,
	}
	if err := consume(reader); err != nil {
		return err
	}
	if reader.exceeded {
		return reader.exceedErr()
	}
	return nil
}
