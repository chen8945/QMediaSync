package rename

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type RenameBase struct {
	scrapePath *models.ScrapePath
	ctx        context.Context
}

// isRollbackVideoFile checks whether filename is a video file using both the
// configured ScrapePath extension list and built-in default video extensions so
// live rollback directory inspection never misses video files when VideoExtList
// is empty or uninitialized.
func isRollbackVideoFile(sp *models.ScrapePath, filename string) bool {
	if sp != nil && sp.IsVideoFile(filename) {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		return false
	}
	if slices.Contains(helpers.DefaultStrmVideoExts, ext) {
		return true
	}
	switch ext {
	case ".strm", ".iso", ".m2ts", ".rmvb", ".mpg", ".mpeg", ".vob", ".f4v":
		return true
	}
	return false
}
