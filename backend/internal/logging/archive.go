package logging

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const archiveTimeFormat = "2006-01-02T15-04-05.000"

type archive struct {
	base            string
	time            time.Time
	raw, gzip, temp bool
	sequence        int
}

func (a archive) expired(index int, now time.Time) bool {
	policy := Snapshot()
	cutoff := now.Add(-time.Duration(policy.MaxAgeDays) * 24 * time.Hour)
	return !a.time.After(now) && (index >= policy.MaxBackups || a.time.Before(cutoff))
}

func archiveParts(path string) (string, string) {
	name := filepath.Base(path)
	ext := filepath.Ext(name)
	return strings.TrimSuffix(name, ext) + "-", ext
}
func availableArchiveName(path string, now time.Time, reserved func(string) bool) (string, error) {
	prefix, ext := archiveParts(path)
	base := filepath.Join(filepath.Dir(path), prefix+now.UTC().Format(archiveTimeFormat))
	for i := range 1000 {
		suffix := ""
		if i > 0 {
			suffix = "-" + strconv.Itoa(i)
		}
		name := base + suffix + ext
		free := true
		for _, ending := range []string{"", ".gz", ".gz.qms-tmp"} {
			if reserved != nil && reserved(name+ending) {
				free = false
				break
			}
			_, err := os.Lstat(name + ending)
			if err == nil {
				free = false
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		if free {
			return name, nil
		}
	}
	return "", fmt.Errorf("日志备份名称冲突：%s", path)
}
func parseArchive(path, name string) (archive, bool) {
	prefix, ext := archiveParts(path)
	a := archive{}
	switch {
	case strings.HasSuffix(name, ext+".gz.qms-tmp"):
		a.temp = true
		name = strings.TrimSuffix(name, ".gz.qms-tmp")
	case strings.HasSuffix(name, ext+".gz"):
		a.gzip = true
		name = strings.TrimSuffix(name, ".gz")
	default:
		a.raw = true
	}
	value, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return a, false
	}
	value, ok = strings.CutSuffix(value, ext)
	if !ok || len(value) < len(archiveTimeFormat) {
		return a, false
	}
	timestamp := value[:len(archiveTimeFormat)]
	stamp, err := time.Parse(archiveTimeFormat, timestamp)
	if err != nil || stamp.Format(archiveTimeFormat) != timestamp {
		return a, false
	}
	suffix := value[len(archiveTimeFormat):]
	if suffix != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(suffix, "-"))
		if err != nil || n < 1 || suffix != "-"+strconv.Itoa(n) {
			return a, false
		}
		a.sequence = n
	}
	a.base = filepath.Join(filepath.Dir(path), name)
	a.time = stamp
	return a, true
}
func maintainArchives(ctx context.Context, path string, active map[string]bool, now time.Time, buffer []byte) error {
	dir, err := os.Open(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	groups := make(map[string]*archive)
	for {
		entries, err := dir.ReadDir(128)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := filepath.Join(filepath.Dir(path), entry.Name())
			if active[PathKey(name)] {
				continue
			}
			a, ok := parseArchive(path, entry.Name())
			if !ok {
				continue
			}
			info, err := os.Lstat(name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			group := groups[a.base]
			if group == nil {
				copy := a
				groups[a.base] = &copy
			} else {
				group.raw = group.raw || a.raw
				group.gzip = group.gzip || a.gzip
				group.temp = group.temp || a.temp
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	var result error
	archives := make([]*archive, 0, len(groups))
	for _, a := range groups {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if !a.raw && !a.gzip {
			if err := removeRegular(a.base + ".gz.qms-tmp"); err != nil {
				result = errors.Join(result, err)
			}
			continue
		}
		archives = append(archives, a)
	}
	sort.Slice(archives, func(i, j int) bool {
		if archives[i].time.Equal(archives[j].time) {
			return archives[i].sequence > archives[j].sequence
		}
		return archives[i].time.After(archives[j].time)
	})
	for i, a := range archives {
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
		if a.expired(i, now) {
			for _, ending := range []string{"", ".gz", ".gz.qms-tmp"} {
				name := a.base + ending
				if active[PathKey(name)] {
					continue
				}
				if !a.expired(i, now) {
					break
				}
				if err := removeRegular(name); err != nil {
					result = errors.Join(result, err)
				}
			}
			continue
		}
		if a.temp {
			if err := removeRegular(a.base + ".gz.qms-tmp"); err != nil {
				result = errors.Join(result, err)
				continue
			}
		}
		if a.raw && a.gzip {
			result = errors.Join(result, fmt.Errorf("原日志与压缩备份同时存在，保留两者：%s", a.base))
			continue
		}
		if a.raw {
			if err := compressArchive(ctx, a.base, buffer); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}
func removeRegular(path string) error {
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
	return os.Remove(path)
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func compressArchive(ctx context.Context, path string, buffer []byte) (err error) {
	input, err := OpenReadFile(path)
	if err != nil {
		return err
	}
	info, err := input.Stat()
	if err != nil {
		_ = input.Close()
		return err
	}
	temp := path + ".gz.qms-tmp"
	output, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		_ = input.Close()
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(temp)
		}
	}()
	writer := gzip.NewWriter(output)
	_, copyErr := io.CopyBuffer(writer, contextReader{ctx, input}, buffer)
	err = errors.Join(copyErr, writer.Close(), output.Close(), input.Close(), ctx.Err())
	if err != nil {
		return err
	}
	// 不覆盖已有目标；单进程 worker 独占归档发布。
	if _, err = os.Lstat(path + ".gz"); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = fmt.Errorf("压缩目标已存在：%s", path)
		}
		return err
	}
	if err = os.Rename(temp, path+".gz"); err != nil {
		return err
	}
	return os.Remove(path)
}
