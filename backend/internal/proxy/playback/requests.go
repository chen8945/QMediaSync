package playback

import (
	"net/url"

	"qmediasync/internal/validation"
)

// RemoteFileURLRequest 远程文件直链请求。
type RemoteFileURLRequest struct {
	UserID   string `json:"userid" form:"userid"`
	PickCode string `json:"pickcode" form:"pickcode"`
	Force    int    `json:"force" form:"force"`
}

// Validate 校验远程文件直链请求。
func (r RemoteFileURLRequest) Validate() error {
	if err := validation.NonBlank("pickcode", r.PickCode); err != nil {
		return err
	}
	return validation.OneOfInt("force", r.Force, []int{0, 1})
}

// Proxy115Request 115/百度下载反代请求。
type Proxy115Request struct {
	URL      string `json:"url" form:"url"`
	Ticket   string `json:"ticket" form:"ticket"`
	BaiduPan string `json:"baidupan" form:"baidupan"`
}

func isValidProxy115Ticket(ticket string) bool {
	if len(ticket) < 32 || len(ticket) > 128 {
		return false
	}
	for i := 0; i < len(ticket); i++ {
		b := ticket[i]
		if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
			return false
		}
	}
	return true
}

// Validate 校验下载反代请求。
func (r Proxy115Request) Validate() error {
	if r.Ticket != "" && r.URL != "" {
		return validation.New("url", "不能同时提供 url 和 ticket 参数")
	}
	if r.Ticket != "" {
		if !isValidProxy115Ticket(r.Ticket) {
			return validation.New("ticket", "代理票据格式无效")
		}
		return nil
	}
	return validation.DownloadProxyURL("url", r.URL)
}

// ParseProxy115Query 解析并校验 /proxy-115 查询参数（支持 url 或短时效 ticket 二选一）。
func ParseProxy115Query(rawQuery string) (Proxy115Request, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return Proxy115Request{}, err
	}
	if len(query["baidupan"]) > 1 || len(query["url"]) > 1 || len(query["ticket"]) > 1 {
		return Proxy115Request{}, validation.New("url", "查询参数重复")
	}
	req := Proxy115Request{
		URL:      query.Get("url"),
		Ticket:   query.Get("ticket"),
		BaiduPan: query.Get("baidupan"),
	}
	if (len(query["ticket"]) == 1) == (len(query["url"]) == 1) {
		return Proxy115Request{}, validation.New("url", "必须且只能提供 url 或 ticket 参数之一")
	}
	if err := req.Validate(); err != nil {
		return Proxy115Request{}, err
	}
	return req, nil
}

// OpenListFileURLRequest OpenList 文件直链请求。
type OpenListFileURLRequest struct {
	AccountID uint   `json:"account_id" form:"account_id"`
	Path      string `json:"path" form:"path"`
}

// Validate 校验 OpenList 文件直链请求。
func (r OpenListFileURLRequest) Validate() error {
	if err := validation.PositiveID("account_id", r.AccountID); err != nil {
		return err
	}
	return validation.NonBlank("path", r.Path)
}
