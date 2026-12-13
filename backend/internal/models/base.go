package models

import (
	"qmediasync/internal/db"

	"gorm.io/gorm"
)

type BaseModel struct {
	ID        uint  `gorm:"primaryKey" json:"id"`
	CreatedAt int64 `gorm:"autoCreateTime:milli" json:"created_at"`
	UpdatedAt int64 `gorm:"autoUpdateTime:milli" json:"updated_at"`
}

func GetTableName(model any) string {
	stmt := &gorm.Statement{DB: db.Db}

	// 解析模型
	if err := stmt.Parse(model); err != nil {
		return ""
	}

	return stmt.Schema.Table
}
