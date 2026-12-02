package models

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/logging"
)

func syncLogID(name string) (uint, bool) {
	value, ok := strings.CutPrefix(name, "sync_")
	if !ok {
		return 0, false
	}
	value, ok = strings.CutSuffix(value, ".log")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseUint(value, 10, strconv.IntSize)
	return uint(id), err == nil && id > 0 && strconv.FormatUint(id, 10) == value
}
func clearOrphanSyncLogs(ctx context.Context) error {
	config := helpers.LogConfigSnapshot()
	active := map[string]bool{}
	for _, path := range []string{config.App, config.V115, config.OpenList, config.TMDB, config.BaiduPan} {
		active[logging.PathKey(filepath.Join(helpers.ConfigDir, path))] = true
	}
	dirs := []string{filepath.Join(helpers.ConfigDir, helpers.SyncLogDir()), filepath.Join(helpers.ConfigDir, "logs", "libs")}
	for i, dir := range dirs {
		if i > 0 && logging.PathKey(dir) == logging.PathKey(dirs[0]) {
			continue
		}
		if err := scanOrphanSyncLogs(ctx, dir, active); err != nil {
			return err
		}
	}
	return nil
}
func scanOrphanSyncLogs(ctx context.Context, dir string, active map[string]bool) error {
	directory, err := os.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer directory.Close()
	var result error
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		entries, readErr := directory.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return errors.Join(result, readErr)
		}
		candidates := map[uint]string{}
		ids := make([]uint, 0, len(entries))
		for _, entry := range entries {
			id, ok := syncLogID(entry.Name())
			if !ok {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if active[logging.PathKey(path)] {
				continue
			}
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			candidates[id] = path
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			var existing []uint
			if err := db.Db.WithContext(ctx).Model(&Sync{}).Where("id IN ?", ids).Pluck("id", &existing).Error; err != nil {
				return errors.Join(result, err)
			}
			for _, id := range existing {
				delete(candidates, id)
			}
			for id, path := range candidates {
				if err := removeOrphanSyncLog(ctx, id, path); err != nil {
					if db.IsMaintenance(db.Db) {
						return errors.Join(result, err)
					}
					result = errors.Join(result, err)
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			return result
		}
	}
}
func removeOrphanSyncLog(ctx context.Context, id uint, path string) error {
	release, err := db.AcquireOperation(ctx, db.Db)
	if err != nil {
		return err
	}
	defer release()
	unlock, err := syncRecordEvents.acquire(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	var count int64
	if err := db.Db.WithContext(ctx).Model(&Sync{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
