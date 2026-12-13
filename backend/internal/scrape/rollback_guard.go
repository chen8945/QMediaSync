package scrape

import (
	"path/filepath"
	"strings"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type rollbackProtectedDir struct {
	path string
	id   string
}

func isRollbackPathLike(value string) bool {
	return strings.Contains(value, "/") || strings.Contains(value, "\\")
}

func normalizeRollbackDirPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func isRollbackPathProtected(candidatePath, protectedPath string) bool {
	candNorm := normalizeRollbackDirPath(candidatePath)
	protNorm := normalizeRollbackDirPath(protectedPath)
	if candNorm == "" || protNorm == "" {
		return false
	}
	if candNorm == protNorm {
		return true
	}
	return helpers.EnsureWithinDir(candNorm, protNorm) == nil
}

func isRollbackProtectedDir(candidatePath, candidateID string, protected ...rollbackProtectedDir) bool {
	candID := strings.TrimSpace(candidateID)
	candPath := strings.TrimSpace(candidatePath)
	if candPath == "" && isRollbackPathLike(candID) {
		candPath = candID
	}
	for _, item := range protected {
		protID := strings.TrimSpace(item.id)
		protPath := strings.TrimSpace(item.path)
		if protPath == "" && isRollbackPathLike(protID) {
			protPath = protID
		}
		if candID != "" && protID != "" {
			if candID == protID {
				return true
			}
			if isRollbackPathLike(candID) && isRollbackPathLike(protID) && isRollbackPathProtected(candID, protID) {
				return true
			}
		}
		if isRollbackPathProtected(candPath, protPath) {
			return true
		}
	}
	return false
}

func rollbackRenameIfNeeded(rename renameImpl, sourceType models.SourceType, fileID, currentName, targetName string) error {
	if fileID == "" || targetName == "" {
		return nil
	}
	if sourceType != models.SourceType115 {
		if filepath.Base(fileID) == targetName {
			return nil
		}
	} else if currentName != "" && filepath.Base(currentName) == targetName {
		return nil
	}
	return rename.Rename(fileID, targetName)
}
