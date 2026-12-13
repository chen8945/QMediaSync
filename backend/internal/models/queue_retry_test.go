package models

import "testing"

func TestTransferTaskRetryPreparationAndLimit(t *testing.T) {
	tests := []struct {
		name           string
		kind           string
		retryCount     int
		maxRetry       int
		wantCanRetry   bool
		wantRetryCount int
		wantError      string
	}{
		{
			name:           "download_retryable",
			kind:           "download",
			retryCount:     0,
			maxRetry:       1,
			wantCanRetry:   true,
			wantRetryCount: 1,
			wantError:      "",
		},
		{
			name:           "download_exhausted",
			kind:           "download",
			retryCount:     1,
			maxRetry:       1,
			wantCanRetry:   false,
			wantRetryCount: 1,
			wantError:      "network",
		},
		{
			name:           "upload_retryable",
			kind:           "upload",
			retryCount:     0,
			maxRetry:       1,
			wantCanRetry:   true,
			wantRetryCount: 1,
			wantError:      "",
		},
		{
			name:           "upload_exhausted",
			kind:           "upload",
			retryCount:     1,
			maxRetry:       1,
			wantCanRetry:   false,
			wantRetryCount: 1,
			wantError:      "network",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.kind {
			case "download":
				task := &DbDownloadTask{Status: DownloadStatusFailed, Error: "network", RetryCount: tc.retryCount}
				if got := task.CanRetry(tc.maxRetry); got != tc.wantCanRetry {
					t.Fatalf("CanRetry(%d) = %v, want %v", tc.maxRetry, got, tc.wantCanRetry)
				}
				task.PrepareDownloadRetry(tc.maxRetry)
				wantStatus := DownloadStatusFailed
				if tc.wantCanRetry {
					wantStatus = DownloadStatusPending
				}
				if task.Status != wantStatus || task.Error != tc.wantError || task.RetryCount != tc.wantRetryCount {
					t.Fatalf("download task after PrepareDownloadRetry = {Status:%v Error:%q RetryCount:%d}, want {Status:%v Error:%q RetryCount:%d}",
						task.Status, task.Error, task.RetryCount, wantStatus, tc.wantError, tc.wantRetryCount)
				}
				if tc.wantCanRetry && task.LastRetryTime == 0 {
					t.Fatal("expected LastRetryTime to be set when retry is prepared")
				}
			case "upload":
				task := &DbUploadTask{Status: UploadStatusFailed, Error: "network", RetryCount: tc.retryCount}
				if got := task.CanRetry(tc.maxRetry); got != tc.wantCanRetry {
					t.Fatalf("CanRetry(%d) = %v, want %v", tc.maxRetry, got, tc.wantCanRetry)
				}
				task.PrepareUploadRetry(tc.maxRetry)
				wantStatus := UploadStatusFailed
				if tc.wantCanRetry {
					wantStatus = UploadStatusPending
				}
				if task.Status != wantStatus || task.Error != tc.wantError || task.RetryCount != tc.wantRetryCount {
					t.Fatalf("upload task after PrepareUploadRetry = {Status:%v Error:%q RetryCount:%d}, want {Status:%v Error:%q RetryCount:%d}",
						task.Status, task.Error, task.RetryCount, wantStatus, tc.wantError, tc.wantRetryCount)
				}
				if tc.wantCanRetry && task.LastRetryTime == 0 {
					t.Fatal("expected LastRetryTime to be set when retry is prepared")
				}
			}
		})
	}
}
