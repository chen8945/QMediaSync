// Copyright (c) 2013-NOW Jinzhu <wosmvp@gmail.com>
// Adapted from GORM SQLite dialector (MIT License) for modernc.org/sqlite.

package sqlite

import "errors"

var (
	ErrConstraintsNotImplemented = errors.New("constraints not implemented on sqlite, consider using DisableForeignKeyConstraintWhenMigrating, more details https://github.com/go-gorm/gorm/wiki/GORM-V2-Release-Note-Draft#all-new-migrator")
)
