package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/db/database"
	"qmediasync/internal/db/sqlite"
	"qmediasync/internal/helpers"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var Db *gorm.DB

const (
	keepAliveInterval    = 30 * time.Second
	keepAlivePingTimeout = 5 * time.Second
)

type keepAliveHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

var (
	keepAliveMu     sync.Mutex
	activeKeepAlive *keepAliveHandle
)

// newDatabaseLogger 统一数据库日志，忽略正常缺失并保留慢查询和真实错误。
// 启用 ParameterizedQueries 避免慢查询或 SQL 错误日志将绑定参数（含密钥、Token、密码哈希）输出到 stdout。
func newDatabaseLogger() logger.Interface {
	return logger.New(
		log.New(os.Stdout, "\r\n", log.LstdFlags), // io writer
		logger.Config{
			SlowThreshold:             200 * time.Millisecond, // 慢 SQL 阈值
			LogLevel:                  logger.Warn,            // 日志级别
			IgnoreRecordNotFoundError: true,                   // 忽略 ErrRecordNotFound（记录未找到）错误
			ParameterizedQueries:      true,                   // 仅输出 SQL 占位模板，禁止回填绑定参数
			Colorful:                  true,                   // 保持现有彩色输出
		},
	)
}

// ensureNewSQLiteFileMode 在创建全新 SQLite 文件时预设 0600 权限，跳过内存库与 URI DSN。
func ensureNewSQLiteFileMode(dbFile string) {
	if dbFile == "" || dbFile == ":memory:" || strings.HasPrefix(dbFile, "file:") || strings.Contains(dbFile, "?") {
		return
	}
	if _, err := os.Stat(dbFile); !errors.Is(err, os.ErrNotExist) {
		return
	}
	f, err := os.OpenFile(dbFile, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return
	}
	_ = f.Close()
}

func buildInitSQLiteDSN(dbFile string) string {
	target := dbFile
	if strings.HasPrefix(target, "file:") {
		if idx := strings.IndexByte(target, '#'); idx >= 0 {
			target = target[:idx]
		}
	}
	const pragmas = "_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	var dsn string
	switch {
	case !strings.Contains(target, "?"):
		dsn = target + "?" + pragmas
	case strings.HasSuffix(target, "?") || strings.HasSuffix(target, "&"):
		dsn = target + pragmas
	default:
		dsn = target + "&" + pragmas
	}
	return sqlite.NormalizeDSN(dsn)
}

// 获取一个数据库连接
func InitSqlite3(dbFile string) *gorm.DB {
	// if !helpers.PathExists(dbFile) {
	// 	return nil
	// }
	ensureNewSQLiteFileMode(dbFile)
	pool, err := OpenMaintenanceSQL(sqlite.DriverName, buildInitSQLiteDSN(dbFile))
	if err != nil {
		panic(fmt.Errorf("创建 SQLite 连接失败：%w", err))
	}
	sqliteDb, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 newDatabaseLogger(),
	})
	if err != nil {
		panic(fmt.Sprintf("failed to connect database: %v", err))
	}

	// 1. 限制连接池为单连接。
	// SQLite 同一时间只允许一个写事务。多连接时，事务读取快照之后如果其他连接提交了写入，
	// 本事务的写升级会立即失败并返回 SQLITE_BUSY（快照冲突），busy_timeout 不会重试这种错误。
	// 单连接把所有语句串行化到进程内的连接锁上排队，写入不再返回 database is locked。
	// 注意：事务体内不得再通过全局 db.Db 发起语句，否则会等待自己持有的连接而死锁。
	sqlDB, dbError := sqliteDb.DB()
	if dbError != nil {
		panic(fmt.Errorf("获取 SQLite 连接失败：%w", dbError))
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)
	sqlDB.SetConnMaxIdleTime(0)
	helpers.AppLogger.Infof("设置 SQLite 连接池成功：最大连接数 %d", 1)

	// 2. 设置 busy_timeout 为 10000 毫秒
	if tx := sqliteDb.Exec("PRAGMA busy_timeout = 10000"); tx.Error != nil {
		panic(fmt.Errorf("设置 busy_timeout 失败：%w", tx.Error))
	} else {
		helpers.AppLogger.Infof("设置 busy_timeout 成功：%s", helpers.FormatDurationMs(10000))
	}

	// 3. 启用 WAL 模式
	if tx := sqliteDb.Exec("PRAGMA journal_mode = WAL"); tx.Error != nil {
		panic(fmt.Errorf("启用 WAL 失败：%w", tx.Error))
	} else {
		helpers.AppLogger.Infof("启用 WAL 成功：%s", "WAL")
	}

	// 可选：调整同步模式以提升写入性能 (从 FULL 改为 NORMAL)
	// 在 WAL 模式下，NORMAL 是安全且更快的选择[citation:2]
	if tx := sqliteDb.Exec("PRAGMA synchronous = NORMAL"); tx.Error != nil {
		panic(fmt.Errorf("设置 synchronous 失败：%w", tx.Error))
	} else {
		helpers.AppLogger.Infof("设置 synchronous 成功：%s", "NORMAL")
	}

	// 4. 启动时执行一次性统计优化（0x10002 = 分析缺少统计信息的全部表）
	if tx := sqliteDb.Exec("PRAGMA optimize=0x10002"); tx.Error != nil {
		helpers.AppLogger.Warnf("执行 SQLite 初始优化失败：%v", tx.Error)
	} else {
		helpers.AppLogger.Debugf("执行 SQLite 初始优化成功：PRAGMA optimize=0x10002")
	}
	return sqliteDb
}

// OptimizeSQLite 在 SQLite 连接上执行 PRAGMA optimize，维护查询规划器统计信息。
// 非 SQLite 连接或空连接时安全返回 nil。
func OptimizeSQLite(conn *gorm.DB) error {
	if conn == nil || conn.Config == nil || conn.Dialector == nil || conn.Dialector.Name() != "sqlite" {
		return nil
	}
	return conn.Exec("PRAGMA optimize").Error
}

// 连接 PostgreSQL 数据库
func ConnectPostgres(dbConfig *database.Config) error {
	if dbConfig == nil {
		return errors.New("PostgreSQL 配置为空")
	}
	StopKeepAlive()
	connStr := BuildPostgresDSN(*dbConfig)
	summary := SafePostgresSummary(*dbConfig)
	var sqlDB *sql.DB
	var openedDB *gorm.DB
	var err error
	maxRetries := 3
	for i := range maxRetries {
		helpers.AppLogger.Infof("连接数据库：%s", summary)
		sqlDB, err = OpenMaintenanceSQL("pgx", connStr)
		if err != nil {
			return fmt.Errorf("创建 PostgreSQL 连接失败：%w", err)
		}
		pg := postgres.New(postgres.Config{DriverName: "pgx", Conn: sqlDB})
		openedDB, err = gorm.Open(pg, &gorm.Config{
			SkipDefaultTransaction: true,
			// 保持 PrepareStmt=false：pgx/v5 原生在每条物理连接上启用 QueryExecModeCacheStatement
			// （按连接 LRU 缓存预编译语句，零跨连接锁竞争且出错自动失效）；
			// 若叠加 GORM 全局 PreparedStmtDB，不仅引入全局读写锁，还会通过 stdlib PrepareContext 绕过
			// pgx LRU 与自动失效机制，在 DDL 迁移或备份恢复重建表后触发 PostgreSQL 0A000 计划缓存失效。
			PrepareStmt: false,
			Logger:      newDatabaseLogger(),
		})
		if err != nil {
			maintenancePools.Delete(sqlDB)
			if closeErr := sqlDB.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
			sqlDB = nil
			openedDB = nil
			helpers.AppLogger.Errorf("连接数据库失败 (%s)：%s", summary, helpers.SafeLogError(err, dbConfig.Password))
			if strings.Contains(err.Error(), "does not exist") {
				if createErr := CreatePostgresDatabase(dbConfig); createErr != nil {
					helpers.AppLogger.Errorf("创建数据库失败：%s", helpers.SafeLogError(createErr, dbConfig.Password))
					return createErr
				}
				continue
			}
			if i == maxRetries-1 {
				return err
			}
			continue
		}
		break
	}
	if sqlDB == nil || openedDB == nil {
		return errors.New("连接 PostgreSQL 失败")
	}
	// 配置连接池
	sqlDB.SetMaxOpenConns(dbConfig.MaxOpenConns) // 最多打开 25 个连接
	sqlDB.SetMaxIdleConns(dbConfig.MaxIdleConns) // 最多 25 个空闲连接
	sqlDB.SetConnMaxLifetime(60 * time.Minute)   // 连接最多使用 60 分钟
	sqlDB.SetConnMaxIdleTime(1 * time.Minute)    // 空闲超过 1 分钟则关闭

	Db = openedDB
	startKeepAlive(Db, keepAliveInterval)
	helpers.AppLogger.Info("成功初始化数据库组件")

	return nil
}

func CreatePostgresDatabase(dbConfig *database.Config) error {
	if dbConfig == nil {
		return errors.New("PostgreSQL 配置为空")
	}
	quotedDBName, err := database.QuotePostgresIdentifier(dbConfig.DBName)
	if err != nil {
		return err
	}
	adminCfg := *dbConfig
	adminCfg.DBName = "postgres"
	connStr := BuildPostgresDSN(adminCfg)
	summary := SafePostgresSummary(adminCfg)
	helpers.AppLogger.Infof("连接数据库：%s", summary)
	sqlDB, cerr := sql.Open("pgx", connStr)
	if cerr != nil {
		helpers.AppLogger.Errorf("连接数据库失败 (%s)：%s", summary, helpers.SafeLogError(cerr, dbConfig.Password))
		return cerr
	}
	defer sqlDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 检查数据库是否存在，没有则新建
	var exists bool
	query := "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)"
	if eerr := sqlDB.QueryRowContext(ctx, query, dbConfig.DBName).Scan(&exists); eerr != nil {
		return eerr
	}

	// 如果不存在，则创建
	if !exists {
		if _, cerr = sqlDB.ExecContext(ctx, "CREATE DATABASE "+quotedDBName); cerr != nil {
			return fmt.Errorf("创建数据库失败：%w", cerr)
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("数据库 %s 创建成功", dbConfig.DBName)
		} else {
			log.Printf("数据库 %s 创建成功", dbConfig.DBName)
		}
	} else {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Infof("数据库 %s 已存在", dbConfig.DBName)
		} else {
			log.Printf("数据库 %s 已存在", dbConfig.DBName)
		}
	}
	return nil
}

func startKeepAlive(targetDB *gorm.DB, interval time.Duration) {
	if interval <= 0 {
		interval = keepAliveInterval
	}
	keepAliveMu.Lock()
	defer keepAliveMu.Unlock()
	stopKeepAliveLocked()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	activeKeepAlive = &keepAliveHandle{cancel: cancel, done: done}
	go keepGormAlive(ctx, targetDB, interval, done)
}

// StopKeepAlive 停止数据库保活协程并等待其退出；未启动时调用或重复调用均为安全空操作。
func StopKeepAlive() {
	keepAliveMu.Lock()
	defer keepAliveMu.Unlock()
	stopKeepAliveLocked()
}

func stopKeepAliveLocked() {
	if activeKeepAlive == nil {
		return
	}
	activeKeepAlive.cancel()
	<-activeKeepAlive.done
	activeKeepAlive = nil
}

// keepGormAlive 使用 GORM 的原始数据库连接进行周期性保活 ping，直到收到取消信号。
func keepGormAlive(ctx context.Context, targetDB *gorm.DB, interval time.Duration, done chan struct{}) {
	defer close(done)
	if interval <= 0 {
		interval = keepAliveInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingDatabase(ctx, targetDB)
		}
	}
}

func pingDatabase(ctx context.Context, targetDB *gorm.DB) {
	if targetDB == nil || targetDB.Config == nil {
		return
	}
	sqlDB, err := targetDB.DB()
	if err != nil {
		helpers.AppLogger.Errorf("获取数据库连接失败：%v", err)
		return
	}
	if sqlDB == nil {
		return
	}
	pingCtx, cancel := context.WithTimeout(ctx, keepAlivePingTimeout)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		if ctx.Err() != nil || errors.Is(err, ErrMaintenance) {
			return
		}
		helpers.AppLogger.Errorf("数据库 ping 失败：%v", err)
	}
}

// IsPostgres 判断当前使用的是否为 PostgreSQL 数据库
func IsPostgres() bool {
	return helpers.GlobalConfig.Db.Engine == helpers.DbEnginePostgres
}

// func ClearDbLock(configRootPath string) {
// 	// 检查数据库文件是否存在
// 	file1 := filepath.Join(configRootPath, "db.db-shm")
// 	file2 := filepath.Join(configRootPath, "db.db-wal")
// 	file3 := filepath.Join(configRootPath, "db.db-journal")
// 	// 检查文件是否存在
// 	if _, err := os.Stat(file1); err == nil {
// 		os.Remove(file1)
// 	}
// 	if _, err := os.Stat(file2); err == nil {
// 		os.Remove(file2)
// 	}
// 	if _, err := os.Stat(file3); err == nil {
// 		os.Remove(file3)
// 	}
// 	helpers.AppLogger.Info("已清除数据库锁文件")
// }
