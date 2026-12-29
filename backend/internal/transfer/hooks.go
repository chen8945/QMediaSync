package transfer

import "qmediasync/internal/models"

// RegisterHooks 向 models 注册由 internal/transfer 实现的全部队列控制、上传下载执行与上传后 STRM 收尾钩子。
// 由 app/bootstrap.go 在启动期统一装配，避免包导入产生进程级副作用。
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

		PrepareStrmGenerationAfterUpload:                          prepareStrmGenerationAfterUpload,
		MarkDirectoryUploadProcessedAfterUploadComplete:           MarkDirectoryUploadProcessedAfterUploadComplete,
		MarkDirectoryUploadProcessedAfterStrmWithDB:               MarkDirectoryUploadProcessedAfterStrmWithDB,
		EnqueueStrmGenerationAfterUpload:                          EnqueueStrmGenerationAfterUpload,
		EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed: EnqueueStrmGenerationAfterUploadAndMarkDirectoryProcessed,
	})
}
