package app

import (
	"bytes"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	synccron "qmediasync/internal/scheduler/cron"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/robfig/cron/v3"
)

func TestZeroValueAppStopIsSafe(t *testing.T) {
	const childEnv = "QMS_TEST_ZERO_VALUE_APP_STOP"
	mode := os.Getenv(childEnv)
	if mode == "" {
		for _, tc := range []string{"uninitialized", "drained_closes_db", "not_drained_preserves_db"} {
			t.Run(tc, func(t *testing.T) {
				command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestZeroValueAppStopIsSafe$", "-test.timeout=20s")
				command.Env = append(os.Environ(), childEnv+"="+tc)
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("App.Stop 子进程验证失败 (%s)：%v\n%s", tc, err, output)
				}
			})
		}
		return
	}

	switch mode {
	case "uninitialized":
		db.Db = nil
		helpers.AppLogger = nil
		requestStatWriter = nil
		// 零值 App 与未初始化全局状态下重复调用 Stop 不应 panic。
		(&App{}).Stop()
		(&App{}).Stop()
	case "drained_closes_db":
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		database := db.InitSqlite3(filepath.Join(t.TempDir(), "stop-drained.db"))
		db.Db = database
		sqlDB, err := database.DB()
		if err != nil {
			t.Fatal(err)
		}
		(&App{}).Stop()
		if err := sqlDB.Ping(); err == nil {
			t.Fatal("drained=true 时 App.Stop 未关闭 db.Db")
		}
	case "not_drained_preserves_db":
		helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
		database := db.InitSqlite3(filepath.Join(t.TempDir(), "stop-undrained.db"))
		db.Db = database
		sqlDB, err := database.DB()
		if err != nil {
			t.Fatal(err)
		}
		defer sqlDB.Close()

		started, release := make(chan struct{}), make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		defer releaseOnce()
		var startOnce sync.Once
		scheduler := cron.New()
		scheduler.Schedule(cron.Every(10*time.Millisecond), cron.FuncJob(func() {
			startOnce.Do(func() {
				close(started)
				<-release
			})
		}))
		synccron.TokenCron = scheduler
		scheduler.Start()
		defer func() {
			releaseOnce()
			<-scheduler.Stop().Done()
		}()

		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("测试定时任务未启动")
		}

		// Cron 等待超限时 drained=false，应保留 db.Db 供未退出的后台任务使用。
		(&App{}).Stop()
		if err := sqlDB.Ping(); err != nil {
			t.Fatalf("drained=false 时 App.Stop 不应关闭 db.Db：%v", err)
		}
	default:
		t.Fatalf("未知子进程模式：%q", mode)
	}
}

func TestMainRouterSecurityHeadersMiddleware(t *testing.T) {
	router := testMainRouter(t)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/api/user/info"},
		{http.MethodGet, "/api/missing"},
		{http.MethodGet, "/api/login"},
		{http.MethodGet, "/nonexistent"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := response.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
				t.Errorf("X-Frame-Options = %q, want SAMEORIGIN", got)
			}
			if got := response.Header().Get("Referrer-Policy"); got != "same-origin" {
				t.Errorf("Referrer-Policy = %q, want same-origin", got)
			}
			if got := response.Header().Get("Content-Security-Policy"); got != "" {
				t.Errorf("主路由不应设置严格 CSP：%q", got)
			}
			if got := response.Header().Get("Strict-Transport-Security"); got != "" {
				t.Errorf("主路由不应设置 HSTS：%q", got)
			}
		})
	}
}

func TestServerTimeoutsAndTLSConfig(t *testing.T) {
	handler := gin.New()
	mainHTTP := newMainHTTPServer(":12333", handler, nil)
	if mainHTTP.ReadHeaderTimeout != 10*time.Second || mainHTTP.IdleTimeout != 90*time.Second || mainHTTP.MaxHeaderBytes != 1<<20 {
		t.Fatalf("主 HTTP 服务超时或请求头限制不符合预期：%+v", mainHTTP)
	}
	if mainHTTP.ReadTimeout != 0 || mainHTTP.WriteTimeout != 0 {
		t.Fatalf("主 HTTP 服务不应限制流媒体读写超时：ReadTimeout=%v WriteTimeout=%v", mainHTTP.ReadTimeout, mainHTTP.WriteTimeout)
	}

	mainHTTPS := newMainHTTPServer(":12332", handler, &tls.Config{MinVersion: tls.VersionTLS12})
	if mainHTTPS.ReadHeaderTimeout != 10*time.Second || mainHTTPS.IdleTimeout != 90*time.Second || mainHTTPS.MaxHeaderBytes != 1<<20 {
		t.Fatalf("主 HTTPS 服务超时或请求头限制不符合预期：%+v", mainHTTPS)
	}
	if mainHTTPS.ReadTimeout != 0 || mainHTTPS.WriteTimeout != 0 {
		t.Fatalf("主 HTTPS 服务不应限制流媒体读写超时：ReadTimeout=%v WriteTimeout=%v", mainHTTPS.ReadTimeout, mainHTTPS.WriteTimeout)
	}
	if mainHTTPS.TLSConfig == nil || mainHTTPS.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("主 HTTPS 服务应强制 TLS 1.2+：%+v", mainHTTPS.TLSConfig)
	}

	setupSrv := newConfigHTTPServer(":12333", handler)
	if setupSrv.Addr != ":12333" ||
		setupSrv.ReadHeaderTimeout != 10*time.Second ||
		setupSrv.ReadTimeout != 30*time.Second ||
		setupSrv.WriteTimeout != 30*time.Second ||
		setupSrv.IdleTimeout != 90*time.Second {
		t.Fatalf("首次配置服务超时配置不符合预期：%+v", setupSrv)
	}

	oldConfig := helpers.GlobalConfig
	helpers.GlobalConfig.HttpHost = "127.0.0.1:0"
	t.Cleanup(func() { helpers.GlobalConfig = oldConfig })

	app := &App{}
	app.StartHttpServer(handler)
	app.serverMu.Lock()
	startedSrv := app.httpServer
	app.serverMu.Unlock()
	if startedSrv == nil || startedSrv.ReadHeaderTimeout != 10*time.Second || startedSrv.IdleTimeout != 90*time.Second {
		t.Fatalf("StartHttpServer 未初始化期望的 HTTP 服务配置：%+v", startedSrv)
	}
	if err := app.shutdownHTTPServers(); err != nil {
		t.Fatalf("shutdownHTTPServers 返回错误：%v", err)
	}
}

func TestSetupTestDBUsesSafeDSNAndSummary(t *testing.T) {
	oldLogger, oldLevel := helpers.AppLogger, helpers.ConfiguredLogLevel()
	var logs bytes.Buffer
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(&logs, "", 0)}
	helpers.SetGlobalLogLevel(helpers.LogLevelInfo)
	t.Cleanup(func() {
		helpers.AppLogger = oldLogger
		helpers.SetGlobalLogLevel(oldLevel)
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connections sync.WaitGroup
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Go(func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				backend := pgproto3.NewBackend(conn, conn)
				if _, err := backend.ReceiveStartupMessage(); err != nil {
					return
				}
				backend.Send(&pgproto3.ErrorResponse{
					Severity: "FATAL",
					Code:     "28P01",
					Message:  "password authentication failed",
				})
				_ = backend.Flush()
			})
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-accepted
		connections.Wait()
	})

	router := newConfigRouter(os.DirFS("../.."), func() (bool, error) { return false, nil }, func() {})
	password := "p@s:s/w?o%r#d secret"
	port := listener.Addr().(*net.TCPAddr).Port
	reqBody := `{"host":"127.0.0.1","port":` + strconv.Itoa(port) + `,"user":"qms_user","password":"` + password + `","database":"qms_db","ssl":false}`
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/config/test-db", strings.NewReader(reqBody)))

	result := readHTTPResponse[any](t, response)
	if response.Code != http.StatusBadRequest || result.ErrorCode != "DATABASE_CONNECTION_FAILED" {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body)
	}
	combined := logs.String() + response.Body.String()
	if strings.Contains(combined, password) || strings.Contains(combined, "p%40s") {
		t.Fatalf("诊断或响应泄露了数据库密码：%s", combined)
	}
	if !strings.Contains(logs.String(), "host=127.0.0.1") || !strings.Contains(logs.String(), "dbname=postgres") {
		t.Fatalf("诊断日志缺少安全连接摘要：%s", logs.String())
	}
}

func TestSetupRouterSecurityHeadersMiddleware(t *testing.T) {
	router := newConfigRouter(os.DirFS("../.."), func() (bool, error) { return false, nil }, func() {})
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/"},
		{http.MethodPost, "/api/config/test-db"},
		{http.MethodGet, "/nonexistent"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := response.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
				t.Errorf("X-Frame-Options = %q, want SAMEORIGIN", got)
			}
			if got := response.Header().Get("Referrer-Policy"); got != "same-origin" {
				t.Errorf("Referrer-Policy = %q, want same-origin", got)
			}
		})
	}
}
