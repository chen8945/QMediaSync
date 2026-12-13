package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/db/database"
	"qmediasync/internal/helpers"
	"qmediasync/internal/httpapi"
	"qmediasync/internal/web/controllers"

	"github.com/gin-gonic/gin"
)

func isInRestrictedDirectory() (bool, string) {
	if runtime.GOOS != "windows" {
		return false, ""
	}

	exePath, err := os.Executable()
	if err != nil {
		return false, ""
	}
	exeDir := filepath.Dir(exePath)

	driveLetter := strings.ToUpper(string(exeDir[0]))
	log.Printf("应用程序路径：%s，盘符：%s", exePath, driveLetter)
	if driveLetter == "C" {
		return true, "应用程序位于 C 盘，建议将应用程序移动到其他盘符（如 D 盘、E 盘等）以避免权限问题"
	}

	restrictedPaths := []string{
		"Program Files",
		"Program Files (x86)",
		"ProgramData",
		"Windows",
	}

	for _, restrictedPath := range restrictedPaths {
		log.Printf("检查目录：%s，是否包含受限路径：%s", exeDir, restrictedPath)
		if strings.Contains(exeDir, restrictedPath) {
			return true, fmt.Sprintf("应用程序位于受限目录 %s 中，建议将应用程序移动到普通用户目录或其他非系统目录", restrictedPath)
		}
	}

	return false, ""
}

type databaseConfigRequest struct {
	Engine       helpers.DbEngine     `json:"engine"`
	PostgresType helpers.PostgresType `json:"postgresType"` // 仅识别旧客户端提交的模式
	Host         string               `json:"host"`
	Port         int                  `json:"port"`
	User         string               `json:"user"`
	Password     string               `json:"password"`
	Database     string               `json:"database"`
	SSL          bool                 `json:"ssl"`
	DropDatabase bool                 `json:"dropDatabase"`
}

func (req databaseConfigRequest) toConfig() (*helpers.Config, error) {
	config := helpers.MakeDefaultConfig()
	config.Db.Engine = req.Engine
	config.Db.PostgresType = req.PostgresType
	if req.Engine == helpers.DbEnginePostgres {
		config.Db.PostgresConfig = helpers.PostgresConfig{
			Host:         req.Host,
			Port:         req.Port,
			User:         req.User,
			Password:     req.Password,
			Database:     req.Database,
			SSL:          req.SSL,
			MaxOpenConns: 25,
			MaxIdleConns: 25,
		}
	}
	if err := config.Db.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func postgresConfigFromParams(host string, port int, user, password, dbName string, ssl bool) database.Config {
	sslMode := "disable"
	if ssl {
		sslMode = "require"
	}
	return database.Config{
		Host:     host,
		Port:     port,
		User:     user,
		Password: password,
		DBName:   dbName,
		SSLMode:  sslMode,
	}
}

func newConfigHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
}

func newConfigRouter(resources fs.FS, prepareRestart func() (bool, error), exit func()) *gin.Engine {
	if helpers.IsRelease {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.Default()
	_ = r.SetTrustedProxies(nil)
	r.Use(controllers.Cors())
	configureHTTPResponses(r)
	r.Use(securityHeadersMiddleware())
	r.Use(defaultAPIBodyLimitMiddleware(defaultAPIBodyLimitBytes))
	// 使用入口提供的资源加载模板
	data, err := fs.ReadFile(resources, "assets/db_config.html")
	if err != nil {
		log.Fatal(err)
	}
	// 创建内存中的 HTML 文件
	tmpl := template.Must(template.New("db_config.html").Parse(string(data)))
	r.SetHTMLTemplate(tmpl)

	r.GET("/", func(c *gin.Context) {
		isRestricted, warningMsg := isInRestrictedDirectory()
		c.HTML(200, "db_config.html", gin.H{
			"title":        "数据库配置",
			"isRestricted": isRestricted,
			"warningMsg":   warningMsg,
			"isWindows":    runtime.GOOS == "windows",
		})
	})

	r.POST("/api/config/test-db", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store, private")
		var req struct {
			Host     string `json:"host"`
			Port     int    `json:"port"`
			User     string `json:"user"`
			Password string `json:"password"`
			Database string `json:"database"`
			SSL      bool   `json:"ssl"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
			return
		}

		adminCfg := postgresConfigFromParams(req.Host, req.Port, req.User, req.Password, "postgres", req.SSL)
		sqlDB, err := sql.Open("pgx", db.BuildPostgresDSN(adminCfg))
		if err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
				Code:    "DATABASE_CONNECTION_FAILED",
				Message: "连接数据库失败，请检查连接配置",
				Cause:   fmt.Errorf("连接 %s 失败：%w", db.SafePostgresSummary(adminCfg), err),
				Secrets: []string{req.Password},
			})
			return
		}
		defer sqlDB.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := sqlDB.PingContext(ctx); err != nil {
			httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
				Code:    "DATABASE_CONNECTION_FAILED",
				Message: "连接数据库失败，请检查连接配置",
				Cause:   fmt.Errorf("连接 %s 失败：%w", db.SafePostgresSummary(adminCfg), err),
				Secrets: []string{req.Password},
			})
			return
		}

		var dbExists bool
		err = sqlDB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", req.Database).Scan(&dbExists)
		if err != nil {
			httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
				Code:    "DATABASE_PROBE_FAILED",
				Message: "检查数据库失败",
				Cause:   fmt.Errorf("探测 %s 失败：%w", db.SafePostgresSummary(adminCfg), err),
				Secrets: []string{req.Password},
			})
			return
		}

		if !dbExists {
			httpapi.Success(c, http.StatusOK, gin.H{"dbExists": false}, "数据库连接成功")
			return
		}

		targetCfg := postgresConfigFromParams(req.Host, req.Port, req.User, req.Password, req.Database, req.SSL)
		sqlDBDb, err := sql.Open("pgx", db.BuildPostgresDSN(targetCfg))
		if err != nil {
			log.Printf("打开目标 PostgreSQL 失败 (%s)：%s", db.SafePostgresSummary(targetCfg), helpers.SafeLogError(err, req.Password))
			httpapi.Success(c, http.StatusOK, gin.H{"dbExists": true, "hasOtherTables": false}, "数据库连接成功")
			return
		}
		defer sqlDBDb.Close()

		var tableCount int
		err = sqlDBDb.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name NOT LIKE 'gorr_%'").Scan(&tableCount)
		if err != nil {
			log.Printf("检查目标 PostgreSQL 表状态失败 (%s)：%s", db.SafePostgresSummary(targetCfg), helpers.SafeLogError(err, req.Password))
			httpapi.Success(c, http.StatusOK, gin.H{"dbExists": true, "hasOtherTables": false}, "数据库连接成功")
			return
		}

		httpapi.Success(c, http.StatusOK, gin.H{"dbExists": true, "hasOtherTables": tableCount > 0}, "数据库连接成功")
	})

	var saveMu sync.Mutex
	var configSaved, restartPrepared bool
	var clearedDatabaseConfig *helpers.Config
	var savedMessage string
	r.POST("/api/config/save", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store, private")
		saveMu.Lock()
		defer saveMu.Unlock()
		if restartPrepared {
			httpapi.Success(c, http.StatusOK, nil, savedMessage)
			return
		}
		if !configSaved {
			yamlConfig := clearedDatabaseConfig
			var req databaseConfigRequest
			if yamlConfig == nil {
				if err := c.ShouldBindJSON(&req); err != nil {
					httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
					return
				}
				var err error
				yamlConfig, err = req.toConfig()
				if err != nil {
					httpapi.Failure(c, http.StatusBadRequest, httpapi.InvalidRequest(err))
					return
				}
			}
			if err := checkLegacyDatabaseState(); err != nil {
				if _, ok := errors.AsType[*os.PathError](err); ok {
					httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "INTERNAL_ERROR", Message: "检查旧数据库状态失败", Cause: err})
				} else {
					httpapi.Failure(c, http.StatusConflict, httpapi.Error{Code: "LEGACY_DATABASE_CONFLICT", Message: "检测到遗留数据库数据，此版本不支持自动迁移，请先妥善处理旧数据", Cause: err})
				}
				return
			}
			if clearedDatabaseConfig == nil && req.Engine == helpers.DbEnginePostgres {
				quotedDatabase, err := database.QuotePostgresIdentifier(req.Database)
				if err != nil {
					httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{Code: "INVALID_REQUEST", Message: "数据库名不合法", Cause: err, FieldErrors: []httpapi.FieldError{{Field: "database", Message: "数据库名不合法"}}})
					return
				}
				if req.DropDatabase {
					adminCfg := postgresConfigFromParams(req.Host, req.Port, req.User, req.Password, "postgres", req.SSL)
					sqlDB, err := sql.Open("pgx", db.BuildPostgresDSN(adminCfg))
					if err != nil {
						httpapi.Failure(c, http.StatusBadRequest, httpapi.Error{
							Code:    "DATABASE_CONNECTION_FAILED",
							Message: "连接数据库失败，请检查连接配置",
							Cause:   fmt.Errorf("连接 %s 失败：%w", db.SafePostgresSummary(adminCfg), err),
							Secrets: []string{req.Password},
						})
						return
					}
					ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
					_, dropErr := sqlDB.ExecContext(ctx, "DROP DATABASE IF EXISTS "+quotedDatabase)
					cancel()
					if dropErr == nil {
						// 清库后固定本次设置，落盘失败的重试不能再次删除数据库。
						clearedDatabaseConfig = yamlConfig
					}
					if err := errors.Join(dropErr, sqlDB.Close()); err != nil {
						var data any
						if clearedDatabaseConfig != nil {
							data = gin.H{"databaseCleared": true}
						}
						httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{
							Code:    "DATABASE_RESET_FAILED",
							Message: "清空数据库失败",
							Cause:   fmt.Errorf("重置 %s 失败：%w", db.SafePostgresSummary(adminCfg), err),
							Secrets: []string{req.Password},
							Data:    data,
						})
						return
					}
				}
			}

			if err := helpers.SaveConfig(yamlConfig); err != nil {
				message := "保存配置失败，请检查配置目录权限"
				var data any
				if clearedDatabaseConfig != nil {
					data = gin.H{"databaseCleared": true}
					message = "数据库已清空，但" + message + "。修复后再次保存将沿用本次数据库设置。"
				}
				httpapi.Failure(c, http.StatusInternalServerError, httpapi.Error{Code: "CONFIG_SAVE_FAILED", Message: message, Cause: err, Secrets: []string{yamlConfig.Db.PostgresConfig.Password}, Data: data})
				return
			}

			configSaved = true
		}

		autoRestart, err := prepareRestart()
		if err != nil {
			log.Printf("配置已保存，但准备自动启动失败：%s", helpers.RedactSensitiveLog(err.Error()))
			httpapi.Success(c, http.StatusOK, gin.H{"restartPending": true}, "配置已保存，但未能自动启动。可点击保存重试；仍失败时，请按当前部署方式停止后重新启动 QMediaSync。启动完成后，请查看日志中的初始化码，刷新此页面创建管理员账号。", "自动启动准备失败")
			return
		}
		message := "配置已保存，配置服务即将退出。请按当前部署方式重启服务；启动完成后，请查看启动日志中的初始化码，手动刷新当前页面，使用初始化码创建首个管理员。"
		if autoRestart {
			message = "配置已保存，正在启动 QMediaSync。启动完成后，请查看日志中的初始化码，刷新此页面创建管理员账号。"
		}
		restartPrepared = true
		savedMessage = message
		httpapi.Success(c, http.StatusOK, nil, message)
		go exit()
	})

	return r
}

func StartConfigWebServer() {
	r := newConfigRouter(build.Resources, helpers.PrepareInitialConfigRestart, func() {
		time.Sleep(time.Second)
		os.Exit(0)
	})

	fmt.Printf("配置服务已启动，请在浏览器中访问：http://ip:12333\n")
	go func() {
		// 第一次启动建议多等一会儿，因为数据库初始化需要时间
		time.Sleep(2 * time.Second)
		helpers.OpenBrowser("http://127.0.0.1:12333")
	}()
	server := newConfigHTTPServer(":12333", r)
	if err := server.ListenAndServe(); err != nil {
		log.Fatalf("启动配置服务失败：%v", err)
	}
}
