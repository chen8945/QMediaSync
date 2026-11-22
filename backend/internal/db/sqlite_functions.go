package db

import (
	"database/sql/driver"
	"fmt"

	"qmediasync/internal/helpers"

	sqliteDriver "github.com/glebarez/go-sqlite"
)

func init() {
	// 函数名区分旧 Unicode 小写索引，升级时只重建一次。
	sqliteDriver.MustRegisterDeterministicScalarFunction("qms_windows_path_key_v2", 1, func(_ *sqliteDriver.FunctionContext, args []driver.Value) (driver.Value, error) {
		if args[0] == nil {
			return nil, nil
		}
		value, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("本地目标路径必须是文本")
		}
		return helpers.WindowsPathKey(value), nil
	})
}
