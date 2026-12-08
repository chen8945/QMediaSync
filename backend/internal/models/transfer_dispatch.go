package models

import (
	"context"
	"sync/atomic"

	"gorm.io/gorm"
)

// TransferHooks 由 internal/transfer 注册，承载上传/下载队列调度、传输执行与上传后 STRM 收尾逻辑。
// models 仅保留纯持久化实体、DB 读写原语与薄转发桥，保持零反向依赖。
type TransferHooks struct {
	HasDefaultDownloadQueue     func() bool
	HasDefaultUploadQueue       func() bool
	SignalDownloadQueue         func()
	SignalUploadQueue           func()
	IsDownloadQueueRunning      func() bool
	IsUploadQueueRunning        func() bool
	UpdateDownloadConcurrency   func(limit int)
	UpdateUploadConcurrency     func(limit int)
	GetDownloadConcurrency      func() int
	GetUploadConcurrency        func() int
	RestartDownloadQueue        func()
	TriggerMediaLibraryDownload func()

	ExecuteDownload         func(ctx context.Context, task *DbDownloadTask)
	Download115File         func(ctx context.Context, task *DbDownloadTask)
	DownloadOpenListFile    func(ctx context.Context, task *DbDownloadTask)
	DownloadBaiduPanFile    func(ctx context.Context, task *DbDownloadTask)
	DownloadMetadataContext func(ctx context.Context, task *DbDownloadTask, rawURL, ua string) error
	FinishPublishedMetadata func(task *DbDownloadTask) bool

	ExecuteUpload                          func(ctx context.Context, task *DbUploadTask)
	Upload115File                          func(ctx context.Context, task *DbUploadTask) bool
	UploadBaiduPanFile                     func(ctx context.Context, task *DbUploadTask) bool
	UploadOpenListFile                     func(ctx context.Context, task *DbUploadTask) bool
	UploadLocalFile                        func(task *DbUploadTask) bool
	FinalizeRemoteCompletedUploadWithClaim func(ctx context.Context, task *DbUploadTask) error
	FinalizeRemoteCompletedUpload          func(ctx context.Context, task *DbUploadTask) error

	PrepareStrmGenerationAfterUpload                          func(ctx context.Context, task *DbUploadTask) (*StrmGenerationTask, error)
	MarkDirectoryUploadProcessedAfterUploadComplete           func(task *DbUploadTask) error
	MarkDirectoryUploadProcessedAfterStrmWithDB               func(tx *gorm.DB, task *DbUploadTask) error
	EnqueueStrmGenerationAfterUpload                          func(ctx context.Context, task *DbUploadTask) error
	EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed func(ctx context.Context, task *DbUploadTask) error
}

var registeredTransferHooks atomic.Pointer[TransferHooks]

// RegisterTransferHooks 注册由 internal/transfer 实现的传输队列与执行钩子。
func RegisterTransferHooks(hooks TransferHooks) {
	copyHooks := hooks
	registeredTransferHooks.Store(&copyHooks)
}

func getTransferHooks() *TransferHooks {
	return registeredTransferHooks.Load()
}
