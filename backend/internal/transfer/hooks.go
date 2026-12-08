package transfer

import (
	"context"

	"qmediasync/internal/models"
	v115open "qmediasync/internal/v115/openapi"
)

func init() {
	RegisterHooks()
}

// RegisterHooks 向 models 注册由 internal/transfer 实现的全部队列控制、上传下载执行与上传后 STRM 收尾钩子。
// app/bootstrap.go 在启动期显式调用，同时 init() 完成幂等默认注册以保证独立测试开箱可用。
func RegisterHooks() {
	models.RegisterTransferHooks(models.TransferHooks{
		HasDefaultDownloadQueue:     func() bool { return DefaultDownloadQueue != nil },
		HasDefaultUploadQueue:       func() bool { return DefaultUploadQueue != nil },
		SignalDownloadQueue:         SignalDownloadQueue,
		SignalUploadQueue:           SignalUploadQueue,
		IsDownloadQueueRunning:      func() bool { return DefaultDownloadQueue != nil && DefaultDownloadQueue.IsRunning() },
		IsUploadQueueRunning:        func() bool { return DefaultUploadQueue != nil && DefaultUploadQueue.IsRunning() },
		UpdateDownloadConcurrency:   UpdateDownloadConcurrency,
		UpdateUploadConcurrency:     UpdateUploadConcurrency,
		GetDownloadConcurrency:      GetDownloadConcurrency,
		GetUploadConcurrency:        GetUploadConcurrency,
		RestartDownloadQueue:        RestartDownloadQueue,
		TriggerMediaLibraryDownload: TriggerMediaLibraryDownloadCheck,

		ExecuteDownload:         ExecuteDownloadTask,
		Download115File:         Download115File,
		DownloadOpenListFile:    DownloadOpenListFile,
		DownloadBaiduPanFile:    DownloadBaiduPanFile,
		DownloadMetadataContext: DownloadMetadataContext,
		FinishPublishedMetadata: FinishPublishedMetadata,

		ExecuteUpload:                          ExecuteUploadTask,
		Upload115File:                          Upload115File,
		UploadBaiduPanFile:                     UploadBaiduPanFile,
		UploadOpenListFile:                     UploadOpenListFile,
		UploadLocalFile:                        UploadLocalFile,
		FinalizeRemoteCompletedUploadWithClaim: FinalizeRemoteCompletedUploadWithClaim,
		FinalizeRemoteCompletedUpload:          FinalizeRemoteCompletedUpload,

		ExecuteUpload115: func(ctx context.Context, task *models.DbUploadTask, client *v115open.OpenClient) (models.Upload115TaskResult, error) {
			return currentUpload115Runner.Upload(ctx, task, client)
		},
		Upload115Multipart: func(ctx context.Context, task *models.DbUploadTask, client *v115open.OpenClient, session *models.UploadSession, info models.Upload115LocalFileInfo) (models.Upload115TaskResult, error) {
			return (Open115UploadRunner{}).UploadMultipart(ctx, task, client, session, info)
		},
		Prepare115UploadSession:                                   prepare115UploadSession,
		PrepareStrmGenerationAfterUpload:                          prepareStrmGenerationAfterUpload,
		MarkDirectoryUploadProcessedAfterUploadComplete:           MarkDirectoryUploadProcessedAfterUploadComplete,
		MarkDirectoryUploadProcessedAfterStrmWithDB:               MarkDirectoryUploadProcessedAfterStrmWithDB,
		EnqueueStrmGenerationAfterUpload:                          EnqueueStrmGenerationAfterUpload,
		EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed: EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed,
	})
}
