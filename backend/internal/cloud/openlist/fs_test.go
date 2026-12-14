package openlist

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"qmediasync/internal/helpers"
)

func TestFileListRefreshDefaults(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })

	tests := []struct {
		name        string
		call        func(*Client) (*FileListResp, error)
		wantRefresh bool
	}{
		{
			name: "FileList 默认刷新上游",
			call: func(client *Client) (*FileListResp, error) {
				return client.FileList(context.Background(), "/", 1, 100)
			},
			wantRefresh: true,
		},
		{
			name: "FileListWithRefresh 可显式关闭刷新",
			call: func(client *Client) (*FileListResp, error) {
				return client.FileListWithRefresh(context.Background(), "/", 1, 100, false)
			},
			wantRefresh: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotRefresh bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/fs/list" {
					t.Fatalf("path = %s，期望 /api/fs/list", r.URL.Path)
				}
				var req struct {
					Refresh bool `json:"refresh"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatalf("解析请求体失败：%v", err)
				}
				gotRefresh = req.Refresh
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":200,"message":"success","data":{"content":[],"total":0}}`))
			}))
			defer server.Close()

			client := NewTemporaryClient(server.URL, "", "", "")
			defer client.Close()
			_, err := tt.call(client)
			if err != nil {
				t.Fatalf("FileList 调用失败：%v", err)
			}
			if gotRefresh != tt.wantRefresh {
				t.Fatalf("refresh = %v，期望 %v", gotRefresh, tt.wantRefresh)
			}
		})
	}
}

func TestKnownHashesOnlyUsesExplicitAlgorithms(t *testing.T) {
	sha1, md5 := KnownHashes(map[string]string{
		" SHA1 ":     " remote-sha1 ",
		"md5":        "remote-md5",
		"hashinfo":   "vendor-value",
		"unknown":    "unknown-value",
		"sha-1-like": "not-sha1",
	})
	if sha1 != "remote-sha1" || md5 != "remote-md5" {
		t.Fatalf("KnownHashes() = (%q, %q)，期望只返回明确算法键", sha1, md5)
	}
}

func TestUploadAuthenticationRecovery(t *testing.T) {
	setupConcurrentClientTest(t)
	SetTokenSaveCallback(nil)
	t.Cleanup(func() { SetTokenSaveCallback(nil) })
	// 超过 512 字节前缀，确保 401 刷新后通过 Seek(0) 完整流式重发文件内容。
	content := strings.Repeat("openlist upload content\n", 256)
	localFile := filepath.Join(t.TempDir(), "重试 upload.txt")
	if err := os.WriteFile(localFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(localFile)
	if err != nil {
		t.Fatal(err)
	}
	wantLastModified := strconv.FormatInt(stat.ModTime().UnixMilli(), 10)
	networkErr := errors.New("upload connection interrupted")
	for _, tc := range []struct {
		name           string
		refresh        bool
		networkFailure bool
		wantUploads    int
		wantLogins     int
	}{
		{name: "刷新后完整重发文件", refresh: true, wantUploads: 2, wantLogins: 1},
		{name: "普通网络错误不重发", networkFailure: true, wantUploads: 1},
		{name: "认证重发网络错误不再重发", refresh: true, networkFailure: true, wantUploads: 2, wantLogins: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uploads, logins int
			client := NewClient(1, "http://openlist.invalid/openlist/", "user", "password", "old-token")
			client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				isUpload := r.URL.Path == "/openlist/api/fs/put"
				resp, err := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/openlist/api/auth/login" {
						logins++
						_, _ = io.WriteString(w, `{"code":200,"data":{"token":"new-token"}}`)
						return
					}
					if !isUpload {
						t.Errorf("意外请求：%s", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					uploads++
					if r.Method != http.MethodPut {
						t.Errorf("上传方法 = %s，期望 PUT", r.Method)
					}
					token := "old-token"
					if uploads > 1 {
						token = "new-token"
					}
					for key, want := range map[string]string{
						"Authorization": token,
						"As-Task":       "true",
						"Overwrite":     "false",
						"Content-Type":  "application/octet-stream",
						"Last-Modified": wantLastModified,
						"User-Agent":    DEFAULTUA,
					} {
						if got := r.Header.Get(key); got != want {
							t.Errorf("第 %d 次上传 %s = %q，期望 %q", uploads, key, got, want)
						}
					}
					if r.ContentLength != int64(len(content)) {
						t.Errorf("第 %d 次上传 ContentLength = %d，期望 %d", uploads, r.ContentLength, len(content))
					}
					rawFilePath := r.Header.Get("File-Path")
					if strings.Contains(rawFilePath, " ") || strings.Contains(rawFilePath, "授权") {
						t.Errorf("File-Path 未对空格和中文编码：%q", rawFilePath)
					}
					if path, err := url.PathUnescape(rawFilePath); err != nil || path != "/media/授权 upload.txt" {
						t.Errorf("上传目标路径 = %q，错误 = %v", path, err)
					}
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != content {
						t.Errorf("第 %d 次上传流式内容不完整：bytes=%d err=%v", uploads, len(body), err)
					}
					if tc.refresh && uploads == 1 {
						_, _ = io.WriteString(w, `{"code":401,"message":"expired","data":null}`)
						return
					}
					_, _ = io.WriteString(w, `{"code":200,"data":{"task":{"id":"uploaded"}}}`)
				}).RoundTrip(r)
				if isUpload && tc.networkFailure && (!tc.refresh || uploads > 1) {
					_ = resp.Body.Close()
					return nil, networkErr
				}
				return resp, err
			}))
			result, err := client.Upload(localFile, `media\授权 upload.txt`)
			if uploads != tc.wantUploads || logins != tc.wantLogins {
				t.Errorf("上传 %d 次，登录 %d 次，期望 %d、%d", uploads, logins, tc.wantUploads, tc.wantLogins)
			}
			if tc.networkFailure {
				if !errors.Is(err, networkErr) {
					t.Errorf("上传错误 = %v，期望网络错误", err)
				}
			} else if err != nil || result == nil || result.ID != "uploaded" {
				t.Errorf("上传结果 = %+v，错误 = %v", result, err)
			}
		})
	}
}

func TestUploadStreamingPutHeadersAndEmptyFile(t *testing.T) {
	setupConcurrentClientTest(t)
	for _, tc := range []struct {
		name       string
		content    string
		remotePath string
	}{
		{name: "中文和空格路径流式上传", content: "streaming-video-chunk-data", remotePath: "/电影 库/测试 影片 01.mkv"},
		{name: "零字节空文件流式上传", content: "", remotePath: "/电影 库/empty file.nfo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localFile := filepath.Join(t.TempDir(), "payload.bin")
			if err := os.WriteFile(localFile, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			stat, err := os.Stat(localFile)
			if err != nil {
				t.Fatal(err)
			}
			wantLastMod := strconv.FormatInt(stat.ModTime().UnixMilli(), 10)

			var gotMethod, gotPath, gotFilePath, gotAsTask, gotOverwrite, gotContentType, gotLastMod, gotBody string
			var gotContentLength int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotFilePath = r.Header.Get("File-Path")
				gotAsTask = r.Header.Get("As-Task")
				gotOverwrite = r.Header.Get("Overwrite")
				gotContentType = r.Header.Get("Content-Type")
				gotLastMod = r.Header.Get("Last-Modified")
				gotContentLength = r.ContentLength
				data, _ := io.ReadAll(r.Body)
				gotBody = string(data)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"code":200,"data":{"task":{"id":"put-task-1"}}}`)
			}))
			defer server.Close()

			c := NewTemporaryClient(server.URL, "", "", "put-token")
			defer c.Close()

			res, err := c.UploadContext(t.Context(), localFile, tc.remotePath)
			if err != nil || res == nil || res.ID != "put-task-1" {
				t.Fatalf("流式上传失败：res=%+v err=%v", res, err)
			}
			if gotMethod != http.MethodPut || gotPath != "/api/fs/put" {
				t.Fatalf("上传端点 = %s %s，期望 PUT /api/fs/put", gotMethod, gotPath)
			}
			if gotAsTask != "true" || gotOverwrite != "false" || gotContentType != "application/octet-stream" || gotLastMod != wantLastMod {
				t.Fatalf("上传请求头不符：As-Task=%q Overwrite=%q Content-Type=%q Last-Modified=%q (want %q)", gotAsTask, gotOverwrite, gotContentType, gotLastMod, wantLastMod)
			}
			if gotContentLength != int64(len(tc.content)) || gotBody != tc.content {
				t.Fatalf("上传正文/长度不符：len=%d body=%q", gotContentLength, gotBody)
			}
			if gotFilePath != helpers.UrlEncode(tc.remotePath) {
				t.Fatalf("File-Path 编码不符：got=%q want=%q", gotFilePath, helpers.UrlEncode(tc.remotePath))
			}
			if decoded, err := url.PathUnescape(gotFilePath); err != nil || decoded != tc.remotePath {
				t.Fatalf("File-Path 解码不符：decoded=%q err=%v", decoded, err)
			}
		})
	}
}

func TestFileTransferRetryPolicy(t *testing.T) {
	previous := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previous })
	for _, operation := range []struct {
		name string
		call func(*Client, string, string, []string) ([]string, error)
	}{
		{name: "move", call: (*Client).MoveWithTasks},
		{name: "copy", call: (*Client).CopyWithTasks},
	} {
		for _, tc := range []struct {
			name           string
			refresh        bool
			networkFailure bool
		}{
			{name: "响应丢失不重发", networkFailure: true},
			{name: "认证恢复后成功", refresh: true},
			{name: "认证恢复后响应丢失不重发", refresh: true, networkFailure: true},
		} {
			t.Run(operation.name+"/"+tc.name, func(t *testing.T) {
				var writes, logins int
				client := NewTemporaryClient("http://openlist.invalid", "user", "password", "old-token")
				defer client.Close()
				client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					isWrite := r.URL.Path == "/api/fs/"+operation.name
					resp, err := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if r.URL.Path == "/api/auth/login" {
							logins++
							_, _ = io.WriteString(w, `{"code":200,"data":{"token":"new-token"}}`)
							return
						}
						if !isWrite || r.Method != http.MethodPost {
							t.Errorf("意外请求：%s %s", r.Method, r.URL.Path)
						}
						writes++
						if tc.refresh && writes == 1 {
							_, _ = io.WriteString(w, `{"code":401,"message":"expired"}`)
							return
						}
						if tc.refresh && r.Header.Get("Authorization") != "new-token" {
							t.Error("认证恢复后未使用新凭据")
						}
						_, _ = io.WriteString(w, `{"code":200,"data":{"tasks":[{"id":"accepted"}]}}`)
					}).RoundTrip(r)
					// 模拟上游已受理写入，但响应在返回途中丢失。
					if isWrite && tc.networkFailure && (!tc.refresh || writes > 1) {
						_ = resp.Body.Close()
						return nil, io.ErrUnexpectedEOF
					}
					return resp, err
				}))
				ids, err := operation.call(client, "/source", "/target", []string{"movie.mkv"})
				wantWrites, wantLogins := 1, 0
				if tc.refresh {
					wantWrites, wantLogins = 2, 1
				}
				if writes != wantWrites || logins != wantLogins {
					t.Errorf("写入 %d 次，登录 %d 次，期望 %d、%d", writes, logins, wantWrites, wantLogins)
				}
				if tc.networkFailure {
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Errorf("错误 = %v，期望保留网络错误", err)
					}
				} else if err != nil || len(ids) != 1 || ids[0] != "accepted" {
					t.Errorf("任务 ID = %v，错误 = %v", ids, err)
				}
			})
		}
	}
}

func TestRenameNoReplace(t *testing.T) {
	previous := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previous })
	for _, tc := range []struct {
		name        string
		target      string
		unsupported bool
		legacy      bool
		wantErr     bool
	}{
		{name: "新名称", target: "new.mkv"},
		{name: "已有目标不覆盖", target: "existing.mkv", wantErr: true},
		{name: "自身名称", target: "source.mkv "},
		{name: "旧服务不支持时禁止回退", target: "new.mkv", unsupported: true, wantErr: true},
		{name: "刮削保留原批量接口", target: "new.mkv", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"source.mkv ": "source", "existing.mkv": "destination"}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				if tc.legacy {
					if r.URL.Path != "/api/fs/batch_rename" {
						t.Errorf("刮削接口被修改：%s", r.URL.Path)
					}
					_, _ = io.WriteString(w, `{"code":200,"data":null}`)
					return
				}
				var req struct {
					Path      string `json:"path"`
					Name      string `json:"name"`
					Overwrite *bool  `json:"overwrite"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if r.URL.Path != "/api/fs/rename" || req.Path != "/source.mkv " || req.Name != tc.target || req.Overwrite == nil || *req.Overwrite {
					t.Errorf("重命名请求不符合不覆盖契约：%s %+v", r.URL.Path, req)
					_, _ = io.WriteString(w, `{"code":400,"message":"invalid request"}`)
					return
				}
				if tc.unsupported {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":404,"message":"unsupported"}`)
					return
				}
				if _, exists := files[req.Name]; exists && req.Name != "source.mkv " {
					_, _ = io.WriteString(w, `{"code":403,"message":"file exists"}`)
					return
				}
				content := files["source.mkv "]
				delete(files, "source.mkv ")
				files[req.Name] = content
				_, _ = io.WriteString(w, `{"code":200,"data":null}`)
			}))
			defer server.Close()
			client := NewTemporaryClient(server.URL, "", "", "fixture-token")
			defer client.Close()
			var err error
			if tc.legacy {
				err = client.Rename("/", "source.mkv ", tc.target)
			} else {
				err = client.RenameNoReplace("/source.mkv ", tc.target)
			}
			if (err != nil) != tc.wantErr || calls != 1 {
				t.Fatalf("错误=%v，期望失败=%v，请求次数=%d", err, tc.wantErr, calls)
			}
			if files["existing.mkv"] != "destination" || (tc.wantErr && files["source.mkv "] != "source") {
				t.Fatalf("不应修改的文件内容发生变化：%v", files)
			}
			if !tc.legacy && !tc.wantErr && files[tc.target] != "source" {
				t.Fatalf("重命名未生效：%v", files)
			}
		})
	}
}

func TestDirListPropagatesCancellation(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fs/dirs" {
			t.Errorf("意外路径：%s", r.URL.Path)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer server.Close()
	client := NewTemporaryClient(server.URL, "", "", "")
	defer client.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := client.DirList(ctx, "/", false); result <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("目录请求未开始")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("期望取消错误，得到%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("目录请求没有随context取消")
	}
}

func TestFileListRejectsIncompleteResponse(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{name: "empty", body: `{"code":200,"data":{"total":0,"content":[]}}`},
		{name: "explicit empty null", body: `{"code":200,"data":{"total":0,"content":null}}`},
		{name: "missing total", body: `{"code":200,"data":{"content":[]}}`, wantErr: true},
		{name: "missing content", body: `{"code":200,"data":{"total":0}}`, wantErr: true},
		{name: "null nonempty", body: `{"code":200,"data":{"total":1,"content":null}}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c := NewTemporaryClient(server.URL, "", "", "test")
			defer c.Close()
			_, err := c.FileList(t.Context(), "/media", 1, 1000)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestDelContextDoesNotAuthenticateAndReplay(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })
	removes, logins := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/fs/remove" {
			removes++
			_, _ = io.WriteString(w, `{"code":401,"message":"expired"}`)
		} else {
			logins++
			_, _ = io.WriteString(w, `{"code":200,"data":{"token":"new"}}`)
		}
	}))
	defer server.Close()
	c := NewTemporaryClient(server.URL, "user", "password", "old")
	defer c.Close()
	if err := c.DelContext(t.Context(), "/media", []string{"movie.mkv"}); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("err=%v", err)
	}
	if removes != 1 || logins != 0 {
		t.Fatalf("removes=%d logins=%d", removes, logins)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.DelContext(ctx, "/media", []string{"movie.mkv"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if removes != 1 {
		t.Fatal("cancelled deletion sent")
	}
}

func TestContextMethodsPropagateCancellation(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })

	for _, tc := range []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{name: "FileDetailContext", call: func(ctx context.Context, c *Client) error { _, err := c.FileDetailContext(ctx, "/a"); return err }},
		{name: "MkdirContext", call: func(ctx context.Context, c *Client) error { return c.MkdirContext(ctx, "/a") }},
		{name: "MoveContext", call: func(ctx context.Context, c *Client) error { return c.MoveContext(ctx, "/a", "/b", []string{"f"}) }},
		{name: "CopyContext", call: func(ctx context.Context, c *Client) error { return c.CopyContext(ctx, "/a", "/b", []string{"f"}) }},
		{name: "RenameContext", call: func(ctx context.Context, c *Client) error { return c.RenameContext(ctx, "/a", "old", "new") }},
		{name: "DelContext", call: func(ctx context.Context, c *Client) error { return c.DelContext(ctx, "/a", []string{"f"}) }},
		{name: "DelNoRetryContext", call: func(ctx context.Context, c *Client) error { return c.DelNoRetryContext(ctx, "/a", []string{"f"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
				}
			}))
			defer server.Close()

			c := NewTemporaryClient(server.URL, "", "", "token")
			defer c.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- tc.call(ctx, c) }()

			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s 未发起 HTTP 请求", tc.name)
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s 期望取消错误，得到 %v", tc.name, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s 未随 context 取消退出", tc.name)
			}
		})
	}
}

func TestDelNoRetryContextDoesNotRetry500ButAllowsSingle401Recovery(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })

	t.Run("no_retry_on_500", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":500,"message":"boom"}`)
		}))
		defer server.Close()

		c := NewTemporaryClient(server.URL, "user", "pass", "tok")
		defer c.Close()
		if err := c.DelNoRetryContext(t.Context(), "/dir", []string{"a.mkv"}); err == nil {
			t.Fatal("HTTP 500 应返回错误")
		}
		if calls != 1 {
			t.Fatalf("DelNoRetryContext 不应对 500 重试，实际请求 %d 次", calls)
		}
	})

	t.Run("single_401_auth_recovery_preserved", func(t *testing.T) {
		var removeCalls, loginCalls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/auth/login":
				loginCalls++
				_, _ = io.WriteString(w, `{"code":200,"data":{"token":"fresh-tok"}}`)
			case "/api/fs/remove":
				removeCalls++
				if r.Header.Get("Authorization") == "expired-tok" {
					_, _ = io.WriteString(w, `{"code":401,"message":"expired"}`)
					return
				}
				_, _ = io.WriteString(w, `{"code":200,"message":"success","data":null}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		c := NewTemporaryClient(server.URL, "user", "pass", "expired-tok")
		defer c.Close()
		if err := c.DelNoRetryContext(t.Context(), "/dir", []string{"a.mkv"}); err != nil {
			t.Fatalf("DelNoRetryContext 单次 401 恢复应成功，实际错误：%v", err)
		}
		if loginCalls != 1 || removeCalls != 2 {
			t.Fatalf("loginCalls=%d removeCalls=%d, want 1 and 2", loginCalls, removeCalls)
		}
	})
}

func TestOpenListMutatingOperationsValidatePathsAndNamesWithoutHTTP(t *testing.T) {
	previousLogger := helpers.OpenListLog
	helpers.OpenListLog = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() { helpers.OpenListLog = previousLogger })

	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{"tasks":[]}}`)
	}))
	t.Cleanup(server.Close)

	c := NewTemporaryClient(server.URL, "", "", "tok")
	t.Cleanup(func() { _ = c.Close() })

	invalidNames := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "dot", value: "."},
		{name: "dotdot", value: ".."},
		{name: "slash_only", value: "/"},
		{name: "backslash_only", value: `\`},
		{name: "nested_slash", value: "a/b"},
		{name: "nested_backslash", value: `a\b`},
		{name: "traversal_slash", value: "../evil"},
	}

	for _, tc := range invalidNames {
		t.Run("reject_entry_name_"+tc.name, func(t *testing.T) {
			if _, err := c.MoveWithTasksContext(t.Context(), "/src", "/dst", []string{tc.value}); err == nil {
				t.Fatalf("MoveWithTasksContext(name=%q) = nil, want error", tc.value)
			}
			if _, err := c.CopyWithTasksContext(t.Context(), "/src", "/dst", []string{tc.value}); err == nil {
				t.Fatalf("CopyWithTasksContext(name=%q) = nil, want error", tc.value)
			}
			if err := c.RenameNoReplaceContext(t.Context(), "/src/ok.mkv", tc.value); err == nil {
				t.Fatalf("RenameNoReplaceContext(newName=%q) = nil, want error", tc.value)
			}
			if err := c.RenameContext(t.Context(), "/src", tc.value, "ok.mkv"); err == nil {
				t.Fatalf("RenameContext(oldName=%q) = nil, want error", tc.value)
			}
			if err := c.RenameContext(t.Context(), "/src", "ok.mkv", tc.value); err == nil {
				t.Fatalf("RenameContext(newName=%q) = nil, want error", tc.value)
			}
			if err := c.DelNoRetryContext(t.Context(), "/src", []string{tc.value}); err == nil {
				t.Fatalf("DelNoRetryContext(name=%q) = nil, want error", tc.value)
			}
			if err := c.DelContext(t.Context(), "/src", []string{tc.value}); err == nil {
				t.Fatalf("DelContext(name=%q) = nil, want error", tc.value)
			}
		})
	}

	t.Run("reject_empty_names_slice", func(t *testing.T) {
		if _, err := c.MoveWithTasksContext(t.Context(), "/src", "/dst", nil); err == nil {
			t.Fatal("MoveWithTasksContext(nil) = nil, want error")
		}
		if _, err := c.CopyWithTasksContext(t.Context(), "/src", "/dst", []string{}); err == nil {
			t.Fatal("CopyWithTasksContext([]) = nil, want error")
		}
		if err := c.DelContext(t.Context(), "/src", nil); err == nil {
			t.Fatal("DelContext(nil) = nil, want error")
		}
		if err := c.DelNoRetryContext(t.Context(), "/src", []string{}); err == nil {
			t.Fatal("DelNoRetryContext([]) = nil, want error")
		}
	})

	invalidDirs := []string{"", "   ", ".", "..", "/.", "/..", "/a/..", "/a/../b", "/a/./b", `\a\..\b`}
	for _, badDir := range invalidDirs {
		t.Run("reject_dir_"+badDir, func(t *testing.T) {
			if _, err := c.MoveWithTasksContext(t.Context(), badDir, "/dst", []string{"a.mkv"}); err == nil {
				t.Fatalf("MoveWithTasksContext(oldPath=%q) = nil, want error", badDir)
			}
			if _, err := c.MoveWithTasksContext(t.Context(), "/src", badDir, []string{"a.mkv"}); err == nil {
				t.Fatalf("MoveWithTasksContext(newPath=%q) = nil, want error", badDir)
			}
			if _, err := c.CopyWithTasksContext(t.Context(), badDir, "/dst", []string{"a.mkv"}); err == nil {
				t.Fatalf("CopyWithTasksContext(oldPath=%q) = nil, want error", badDir)
			}
			if _, err := c.CopyWithTasksContext(t.Context(), "/src", badDir, []string{"a.mkv"}); err == nil {
				t.Fatalf("CopyWithTasksContext(newPath=%q) = nil, want error", badDir)
			}
			if err := c.RenameContext(t.Context(), badDir, "a.mkv", "b.mkv"); err == nil {
				t.Fatalf("RenameContext(path=%q) = nil, want error", badDir)
			}
			if err := c.DelContext(t.Context(), badDir, []string{"a.mkv"}); err == nil {
				t.Fatalf("DelContext(path=%q) = nil, want error", badDir)
			}
		})
	}

	for _, rootTarget := range []string{"", "   ", "/", "//", `\`, "/.", "/..", "/a/..", "/a/../b"} {
		t.Run("reject_rename_no_replace_target_"+rootTarget, func(t *testing.T) {
			if err := c.RenameNoReplaceContext(t.Context(), rootTarget, "new.mkv"); err == nil {
				t.Fatalf("RenameNoReplaceContext(%q) = nil, want error", rootTarget)
			}
		})
	}

	if calls != 0 {
		t.Fatalf("invalid OpenList mutations triggered %d upstream HTTP requests, want 0", calls)
	}

	t.Run("allow_root_parent_dest_and_literal_space_entries", func(t *testing.T) {
		if _, err := c.MoveWithTasksContext(t.Context(), "/", "/", []string{" "}); err != nil {
			t.Fatalf("MoveWithTasksContext root literal space error = %v", err)
		}
		if _, err := c.CopyWithTasksContext(t.Context(), "/src", "/", []string{"Good, Bad.mkv"}); err != nil {
			t.Fatalf("CopyWithTasksContext into root error = %v", err)
		}
		if err := c.RenameNoReplaceContext(t.Context(), "/ ", " "); err != nil {
			t.Fatalf("RenameNoReplaceContext literal space error = %v", err)
		}
		if err := c.RenameContext(t.Context(), "/", " ", "new.mkv "); err != nil {
			t.Fatalf("RenameContext root literal space error = %v", err)
		}
		if err := c.DelContext(t.Context(), "/", []string{" "}); err != nil {
			t.Fatalf("DelContext root literal space error = %v", err)
		}
		if calls != 5 {
			t.Fatalf("valid OpenList mutations triggered %d requests, want 5", calls)
		}
	})
}
