package transfer

import (
	"testing"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/models"
)

func TestApplyBaiduUploadResponseOnlyUsesAvailableRemoteFields(t *testing.T) {
	fsID := int64(123456)
	md5 := "remote-md5"
	mtime := int32(1_700_000_000)
	task := &models.DbUploadTask{}
	gotMtime, hasMtime := ApplyBaiduUploadResponse(task, &baidupan.UploadResult{
		FsId:  &fsID,
		Md5:   &md5,
		Mtime: &mtime,
	})
	if task.RemoteFileId != "123456" || task.RemoteMd5 != "remote-md5" || !hasMtime || gotMtime != int64(mtime) {
		t.Fatalf("百度上传响应写入结果 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	zeroMtime := int32(0)
	zeroFsID := int64(654321)
	zeroMD5 := "zero-mtime-md5"
	task = &models.DbUploadTask{}
	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, &baidupan.UploadResult{
		FsId:  &zeroFsID,
		Md5:   &zeroMD5,
		Mtime: &zeroMtime,
	})
	if task.RemoteFileId != "654321" || task.RemoteMd5 != "zero-mtime-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("零值修改时间响应 = task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	task = &models.DbUploadTask{RemoteFileId: "known-id", RemoteMd5: "known-md5"}
	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, &baidupan.UploadResult{})
	if task.RemoteFileId != "known-id" || task.RemoteMd5 != "known-md5" || hasMtime || gotMtime != 0 {
		t.Fatalf("缺少可选字段时不应覆盖已有身份或伪造修改时间: task=%+v mtime=%d hasMtime=%t", task, gotMtime, hasMtime)
	}

	gotMtime, hasMtime = ApplyBaiduUploadResponse(task, nil)
	if hasMtime || gotMtime != 0 {
		t.Fatalf("空响应不应提供修改时间: mtime=%d hasMtime=%t", gotMtime, hasMtime)
	}
}
