package models

import (
	"context"
	"errors"
	"fmt"

	"qmediasync/internal/db"
)

// SavePublishedMetadataHash 持久化已校验并落盘的元数据内容摘要，用于发布后恢复。
func (task *DbDownloadTask) SavePublishedMetadataHash(hash string) error {
	return task.savePublishedMetadata(hash)
}

func (task *DbDownloadTask) savePublishedMetadata(hash string) error {
	if err := db.Db.Model(task).Update("published_sha256", hash).Error; err != nil {
		return fmt.Errorf("保存元数据恢复信息失败：%w", err)
	}
	task.PublishedSHA256 = hash
	return nil
}

func (task *DbDownloadTask) downloadMetadata(url, ua string) error {
	return task.downloadMetadataContext(context.Background(), url, ua)
}

func (task *DbDownloadTask) downloadMetadataContext(ctx context.Context, url, ua string) error {
	if hooks := getTransferHooks(); hooks != nil && hooks.DownloadMetadataContext != nil {
		return hooks.DownloadMetadataContext(ctx, task, url, ua)
	}
	return errors.New("下载执行器尚未初始化")
}

func (task *DbDownloadTask) finishPublishedMetadata() bool {
	if hooks := getTransferHooks(); hooks != nil && hooks.FinishPublishedMetadata != nil {
		return hooks.FinishPublishedMetadata(task)
	}
	return false
}
