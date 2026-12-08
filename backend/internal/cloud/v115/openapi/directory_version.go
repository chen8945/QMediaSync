package v115open

import (
	"net/http"
	"net/url"
	"strings"

	cloudtypes "qmediasync/internal/cloudkit/types"
)

// DirectoryReadVersion 返回账号内指定目录的写入版本；未知位置的写入影响整个账号。
// 写入失败也改变版本，因为请求可能已经在远端执行。
func DirectoryReadVersion(accountID uint, directoryID string) (uint64, bool) {
	return cloudtypes.DirectoryReadVersion(accountID, directoryID)
}

func beginDirectoryWrite(accountID uint, directoryID string) func() {
	return cloudtypes.BeginDirectoryWrite(accountID, directoryID)
}

// 请求方法不能表示是否修改目录：下载地址和路径详情也是 POST。
func beginRequestDirectoryWrite(accountID uint, rawURL string, req *openAPIRequest) func() {
	noop := func() {}
	if req == nil || req.spec.Method == http.MethodGet || req.spec.Method == http.MethodHead {
		return noop
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return beginDirectoryWrite(accountID, "")
	}
	var directoryID string
	switch parsed.Path {
	case "/open/folder/get_info", "/open/ufile/downurl", "/open/video/play", "/open/upload/get_token",
		"/open/authDeviceCode", "/open/deviceCodeToToken", "/open/refreshToken":
		return noop
	case "/open/ufile/copy", "/open/folder/add":
		directoryID = req.spec.FormBody.Get("pid")
	case "/open/ufile/delete":
		directoryID = req.spec.FormBody.Get("parent_id")
	case "/open/upload/init", "/open/upload/resume":
		if target, ok := strings.CutPrefix(req.spec.FormBody.Get("target"), "U_1_"); ok {
			directoryID = target
		}
		// 移动和改名未携带原父目录；未知接口也保守地只使当前账号失效。
	}
	return beginDirectoryWrite(accountID, directoryID)
}
