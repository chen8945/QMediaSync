package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
	"qmediasync/internal/validation"
)

func setupWebhookServiceTestDB(t *testing.T) (map[models.SourceType]*models.SyncPath, *WebhookService) {
	t.Helper()
	account115, sp115 := setupPipelineConcurrentTestDB(t)
	_ = account115
	if err := db.Db.AutoMigrate(&models.StrmWebhookRequest{}); err != nil {
		t.Fatal(err)
	}

	accountBaidu := &models.Account{SourceType: models.SourceTypeBaiduPan, Name: "baidu", UserId: "u-baidu"}
	if err := db.Db.Create(accountBaidu).Error; err != nil {
		t.Fatal(err)
	}
	spBaidu := &models.SyncPath{
		AccountId:  accountBaidu.ID,
		SourceType: models.SourceTypeBaiduPan,
		LocalPath:  t.TempDir(),
		RemotePath: "/baidu_media",
		BaseCid:    "/baidu_media",
	}
	if err := db.Db.Create(spBaidu).Error; err != nil {
		t.Fatal(err)
	}

	accountOL := &models.Account{SourceType: models.SourceTypeOpenList, Name: "openlist", BaseUrl: "http://ol.local:5244"}
	if err := db.Db.Create(accountOL).Error; err != nil {
		t.Fatal(err)
	}
	spOL := &models.SyncPath{
		AccountId:  accountOL.ID,
		SourceType: models.SourceTypeOpenList,
		LocalPath:  t.TempDir(),
		RemotePath: "/openlist_media",
		BaseCid:    "/openlist_media",
	}
	if err := db.Db.Create(spOL).Error; err != nil {
		t.Fatal(err)
	}

	localSrc := t.TempDir()
	spLocal := &models.SyncPath{
		AccountId:  0,
		SourceType: models.SourceTypeLocal,
		LocalPath:  t.TempDir(),
		RemotePath: localSrc,
		BaseCid:    localSrc,
	}
	if err := db.Db.Create(spLocal).Error; err != nil {
		t.Fatal(err)
	}

	paths := map[models.SourceType]*models.SyncPath{
		models.SourceType115:      sp115,
		models.SourceTypeBaiduPan: spBaidu,
		models.SourceTypeOpenList: spOL,
		models.SourceTypeLocal:    spLocal,
	}
	return paths, NewWebhookService()
}

func TestWebhookServiceSubmitFileAllFourSourcesAndPreserve115Spaces(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)

	// 1. 115：自动匹配 + 保留目录和文件名首尾空格 + upsert + delete + refresh_media_servers。
	res115, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SourceType:          models.SourceType115,
		DownloadMeta:        true,
		RefreshMediaServers: true,
		WebhookFileItem: WebhookFileItem{
			Action:     WebhookFileActionUpsert,
			RemotePath: "/remote/ 带空格目录 / 带空格电影 .mkv",
		},
	})
	if err != nil {
		t.Fatalf("SubmitWebhookFile(115) failed: %v", err)
	}
	if res115.AcceptedCount != 1 || res115.ReusedCount != 0 || len(res115.TaskIDs) != 1 || res115.RequestID == "" {
		t.Fatalf("unexpected 115 result: %+v", res115)
	}
	task115, err := models.GetStrmGenerationTaskByID(res115.TaskIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if task115.Path != "/remote/ 带空格目录 " || task115.FileName != " 带空格电影 .mkv" {
		t.Fatalf("115 空格未保留: path=%q file_name=%q", task115.Path, task115.FileName)
	}
	if !task115.RefreshEmby || task115.RequestId != res115.RequestID || task115.TaskType != models.StrmGenerationTaskTypeFile {
		t.Fatalf("115 task fields unexpected: %+v", task115)
	}

	// delete 动作创建独立 file_delete 任务，不与 upsert 冲突。
	resDel, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:          paths[models.SourceType115].ID,
		RefreshMediaServers: true,
		WebhookFileItem: WebhookFileItem{
			Action:     WebhookFileActionDelete,
			RemotePath: "/remote/ 带空格目录 / 带空格电影 .mkv",
		},
	})
	if err != nil {
		t.Fatalf("SubmitWebhookFile(delete) failed: %v", err)
	}
	if resDel.TaskIDs[0] == res115.TaskIDs[0] {
		t.Fatal("delete 任务不应复用 upsert 任务")
	}
	taskDel, _ := models.GetStrmGenerationTaskByID(resDel.TaskIDs[0])
	if taskDel.TaskType != models.StrmGenerationTaskTypeFileDelete {
		t.Fatalf("delete task type = %s want file_delete", taskDel.TaskType)
	}

	// 2. BaiduPan
	resBaidu, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SourceType:          models.SourceTypeBaiduPan,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/baidu_media/Movies/film.mkv"},
	})
	if err != nil || resBaidu.AcceptedCount != 1 {
		t.Fatalf("SubmitWebhookFile(baidupan) failed: res=%+v err=%v", resBaidu, err)
	}

	// 3. OpenList
	resOL, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SourceType:      models.SourceTypeOpenList,
		WebhookFileItem: WebhookFileItem{RemotePath: "/openlist_media/Anime/ep01.mp4"},
	})
	if err != nil || resOL.AcceptedCount != 1 {
		t.Fatalf("SubmitWebhookFile(openlist) failed: res=%+v err=%v", resOL, err)
	}

	// 4. Local（零 HTTP 调用）
	localFile := filepath.Join(paths[models.SourceTypeLocal].RemotePath, "Show", "s01e01.mkv")
	if err := os.MkdirAll(filepath.Dir(localFile), 0o755); err != nil {
		t.Fatal(err)
	}
	resLocal, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SourceType:      models.SourceTypeLocal,
		WebhookFileItem: WebhookFileItem{RemotePath: localFile},
	})
	if err != nil || resLocal.AcceptedCount != 1 {
		t.Fatalf("SubmitWebhookFile(local) failed: res=%+v err=%v", resLocal, err)
	}

	// 拒绝 local_path。
	if _, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      paths[models.SourceType115].ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/a.mkv", LocalPath: "/tmp/hack.strm"},
	}); err == nil {
		t.Fatal("包含 local_path 的请求必须被拒绝")
	}
}

func TestWebhookServiceBatchCap200AndZeroNPlusOne(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 超过 200 条硬上限直接拒绝。
	tooMany := make([]WebhookFileItem, MaxWebhookBatchSize+1)
	for i := range tooMany {
		tooMany[i] = WebhookFileItem{RemotePath: fmt.Sprintf("/remote/v%d.mkv", i)}
	}
	_, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items:      tooMany,
	})
	if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("201 条批量请求应返回 validation.Error，got=%v", err)
	}

	// 2. 合法 50 条批量请求：统计 SQL 查询次数验证零 N+1（固定常数级查询）。
	items := make([]WebhookFileItem, 50)
	for i := range items {
		items[i] = WebhookFileItem{RemotePath: fmt.Sprintf("/remote/batch/ep-%03d.mkv", i)}
	}
	var selectCount atomic.Int64
	const cbName = "test:webhook_batch_query_counter"
	if err := db.Db.Callback().Query().Before("gorm:query").Register(cbName, func(*gorm.DB) {
		selectCount.Add(1)
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

	res, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items:               items,
	})
	if err != nil {
		t.Fatalf("50 条批量提交失败: %v", err)
	}
	if res.AcceptedCount != 50 || res.FailedCount != 0 || res.ParentTaskID == 0 || len(res.TaskIDs) != 50 {
		t.Fatalf("unexpected batch result: %+v", res)
	}
	// 50 条入队应只需极少常数次 SELECT（加载 syncPath + 查活跃父任务 + 批查活跃单任务），绝不能出现 >= 50 次 N+1 查询！
	if queries := selectCount.Load(); queries > 10 {
		t.Fatalf("批量入队触发了 DB N+1：50 条文件执行了 %d 次 SELECT 查询", queries)
	}

	// 3. 全批校验失败应返回 WebhookBatchAllRejectedError，且 TaskIDs 为非 nil 空切片。
	badRes, badErr := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/outside/a.mkv"},
			{RemotePath: "/outside/b.mkv"},
		},
	})
	if _, ok := errors.AsType[*WebhookBatchAllRejectedError](badErr); !ok {
		t.Fatalf("全批拒绝应返回 *WebhookBatchAllRejectedError，got=%v", badErr)
	}
	if badRes.TaskIDs == nil || len(badRes.TaskIDs) != 0 || badRes.FailedCount != 2 {
		t.Fatalf("全批拒绝响应异常: %+v", badRes)
	}
}

func TestWebhookServiceBatchOrderIndependentIdempotencyAndCrossDedup(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 顺序无关幂等：[A, B, C] 与乱序重试 [C, A, B] 命中同一父任务与对应子任务。
	first, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/s1/a.mkv"},
			{RemotePath: "/remote/s1/b.mkv"},
			{RemotePath: "/remote/s1/c.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("first batch failed: %v", err)
	}
	reordered, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/s1/c.mkv"},
			{RemotePath: "/remote/s1/a.mkv"},
			{RemotePath: "/remote/s1/b.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("reordered batch failed: %v", err)
	}
	if reordered.ParentTaskID != first.ParentTaskID || reordered.ReusedCount != 3 {
		t.Fatalf("乱序批量未命中幂等复用：first=%+v reordered=%+v", first, reordered)
	}
	// 验证重排后每个 item 仍准确映射回自身原本的子任务 ID。
	if reordered.Results[0].TaskID != first.Results[2].TaskID ||
		reordered.Results[1].TaskID != first.Results[0].TaskID ||
		reordered.Results[2].TaskID != first.Results[1].TaskID {
		t.Fatalf("乱序批量子任务 ID 映射错位: first=%+v reordered=%+v", first.Results, reordered.Results)
	}

	// 2. 跨批量/单条去重：批量子任务活跃期间，单文件请求直接复用该活跃子任务。
	singleReuse, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/s1/a.mkv"},
	})
	if err != nil {
		t.Fatalf("single cross-dedup failed: %v", err)
	}
	if singleReuse.ReusedCount != 1 || singleReuse.TaskIDs[0] != first.Results[0].TaskID {
		t.Fatalf("单文件请求应复用活跃批量子任务: got=%+v wantTaskID=%d", singleReuse, first.Results[0].TaskID)
	}

	// 3. 跨单条/批量去重：先提交单文件 D，再提交批量 [D, E]，D 复用单文件任务，新批量父任务 TotalItems=1（只含 E）。
	singleD, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "idem-single-d",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/s2/d.mkv"},
	})
	if err != nil {
		t.Fatalf("single D failed: %v", err)
	}
	// 相同 Idempotency-Key 重复提交单文件 D 必须复用。
	singleD2, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "idem-single-d",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/s2/d.mkv"},
	})
	if err != nil || singleD2.ReusedCount != 1 || singleD2.TaskIDs[0] != singleD.TaskIDs[0] {
		t.Fatalf("Idempotency-Key 未复用单文件任务: %+v err=%v", singleD2, err)
	}

	// 再提交无 Idempotency-Key 的单文件 F + 批量 [F, G]。
	singleF, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/s2/f.mkv"},
	})
	if err != nil {
		t.Fatal(err)
	}
	batchFG, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/s2/f.mkv"},
			{RemotePath: "/remote/s2/g.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("batch [F,G] failed: %v", err)
	}
	if batchFG.Results[0].TaskID != singleF.TaskIDs[0] || !batchFG.Results[0].Reused {
		t.Fatalf("批量中的 F 应复用已有活跃单任务: %+v", batchFG.Results)
	}
	parentFG, err := models.GetStrmGenerationTaskByID(batchFG.ParentTaskID)
	if err != nil || parentFG.TotalItems != 1 {
		t.Fatalf("新批量父任务 TotalItems 应为 1（仅含新建子项 G），got=%+v err=%v", parentFG, err)
	}
}

func TestWebhookServiceDirectoryListDetailAndCancel(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]
	spBaidu := paths[models.SourceTypeBaiduPan]

	// 1. 目录触发支持四类来源 + Idempotency-Key + 115 空格。
	dirRes1, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SourceType:          models.SourceType115,
		DirectoryPath:       "/remote/ 带空格季目录 ",
		RefreshMediaServers: true,
		IdempotencyKey:      "dir-idem-1",
	})
	if err != nil || dirRes1.AcceptedCount != 1 {
		t.Fatalf("SubmitWebhookDirectory(115) failed: res=%+v err=%v", dirRes1, err)
	}
	dirRes2, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SourceType:          models.SourceType115,
		DirectoryPath:       "/remote/ 带空格季目录 ",
		RefreshMediaServers: true,
		IdempotencyKey:      "dir-idem-1",
	})
	if err != nil || dirRes2.ReusedCount != 1 || dirRes2.TaskIDs[0] != dirRes1.TaskIDs[0] {
		t.Fatalf("目录 Idempotency-Key 应复用: %+v err=%v", dirRes2, err)
	}

	batchRes, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          spBaidu.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/baidu_media/ep1.mkv"},
			{RemotePath: "/baidu_media/ep2.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("baidu batch failed: %v", err)
	}

	// 写入脱敏错误信息验证 List/Detail 脱敏。
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", dirRes1.TaskIDs[0]).
		Update("last_error", "upstream failed access_token=secret-token-value").Error; err != nil {
		t.Fatal(err)
	}

	// 2. ListStrmTasks 分页 + source_type / task_type 过滤。
	listBaidu, err := svc.ListStrmTasks(context.Background(), StrmTaskListQuery{
		Page:       1,
		PageSize:   10,
		SourceType: models.SourceTypeBaiduPan,
	})
	if err != nil || listBaidu.Total != 1 || listBaidu.Items[0].ID != batchRes.ParentTaskID {
		t.Fatalf("ListStrmTasks(baidupan) unexpected: %+v err=%v", listBaidu, err)
	}

	// 3. GetStrmTaskDetail 支持按 request_id 查询 + include_children + 脱敏 error_message。
	detailByReq, err := svc.GetStrmTaskDetail(context.Background(), 0, StrmTaskDetailOptions{
		RequestID:       batchRes.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("GetStrmTaskDetail(request_id) failed: %v", err)
	}
	if detailByReq.ID != batchRes.ParentTaskID || len(detailByReq.Children) != 2 || detailByReq.ChildSummary == nil || detailByReq.ChildSummary.Pending != 2 {
		t.Fatalf("batch detail unexpected: %+v", detailByReq)
	}

	dirDetail, err := svc.GetStrmTaskDetail(context.Background(), dirRes1.TaskIDs[0], StrmTaskDetailOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if dirDetail.DirectoryPath != "/remote/ 带空格季目录 " || dirDetail.ErrorMessage == "" || dirDetail.ErrorMessage == "upstream failed access_token=secret-token-value" {
		t.Fatalf("dir detail 路径或脱敏异常: %+v", dirDetail)
	}

	// 4. CancelStrmTask 取消批量父任务应连带取消所有活跃子任务。
	cancelRes, err := svc.CancelStrmTask(context.Background(), batchRes.ParentTaskID)
	if err != nil {
		t.Fatalf("CancelStrmTask(batch) failed: %v", err)
	}
	if cancelRes.Task.Status != models.StrmGenerationStatusCancelled || len(cancelRes.CancelledTaskIDs) != 3 {
		t.Fatalf("cancel batch unexpected: %+v", cancelRes)
	}
	// 再次取消已取消任务保持幂等。
	cancelAgain, err := svc.CancelStrmTask(context.Background(), batchRes.ParentTaskID)
	if err != nil || !cancelAgain.AlreadyCancelled {
		t.Fatalf("重复取消应幂等返回 AlreadyCancelled=true: %+v err=%v", cancelAgain, err)
	}

	// 已完成任务不可取消。
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", dirRes1.TaskIDs[0]).
		Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CancelStrmTask(context.Background(), dirRes1.TaskIDs[0]); !errors.Is(err, ErrStrmTaskNotCancellable) {
		t.Fatalf("已完成任务应返回 ErrStrmTaskNotCancellable，got=%v", err)
	}

	// 5. 结合运行中管道测试取消正在执行的单文件任务。
	service := newTestGenerationService(t, sp115, &models.Account{BaseModel: models.BaseModel{ID: sp115.AccountId}, SourceType: models.SourceType115, UserId: "u115"})
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	service.resolveStrmOwner = func(ctx context.Context, _ *SyncStrm, _ *SyncFileCache, _ *generationDirectory) (bool, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		return false, ctx.Err()
	}
	pipeline := NewStrmGenerationPipeline(StrmGenerationPipelineOptions{
		Service:          service,
		WorkerCount:      2,
		FallbackInterval: 5 * time.Second,
	})
	t.Cleanup(pipeline.Stop)
	pipeline.Start(context.Background())

	liveSvc := NewWebhookService(pipeline)
	liveRes, err := liveSvc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID: sp115.ID,
		WebhookFileItem: WebhookFileItem{
			FileID:   "live-cancel-file",
			ParentID: "root-115",
			PickCode: "live-cancel-pick",
			Path:     "/remote",
			FileName: "live.mkv",
			FileSize: 2048,
			Sha1:     "sha-live",
			Mtime:    1700000900_000,
		},
	})
	if err != nil {
		t.Fatalf("live submit failed: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("任务未在管道中被唤醒执行")
	}
	if _, err := liveSvc.CancelStrmTask(context.Background(), liveRes.TaskIDs[0]); err != nil {
		t.Fatalf("CancelStrmTask(live running) failed: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("CancelStrmTask 未即时取消运行中任务上下文")
	}
}

func TestWebhookServicePathTraversalAndFileNameValidationBypass(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]
	spBaidu := paths[models.SourceTypeBaiduPan]
	spOL := paths[models.SourceTypeOpenList]
	spLocal := paths[models.SourceTypeLocal]

	cases := []struct {
		name string
		req  WebhookFileRequest
	}{
		{
			name: "115 file_name 相对路径穿越至兄弟目录",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				WebhookFileItem: WebhookFileItem{Path: "/remote", FileName: "../Other/target.mkv"},
			},
		},
		{
			name: "115 file_name 多级路径穿越",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				WebhookFileItem: WebhookFileItem{Path: "/remote", FileName: "../../etc/passwd"},
			},
		},
		{
			name: "baidupan file_name 路径穿越",
			req: WebhookFileRequest{
				SyncPathID:      spBaidu.ID,
				WebhookFileItem: WebhookFileItem{Path: "/baidu_media", FileName: "../Other/target.mkv"},
			},
		},
		{
			name: "baidupan file_id 末尾双点穿越",
			req: WebhookFileRequest{
				SyncPathID:      spBaidu.ID,
				WebhookFileItem: WebhookFileItem{FileID: "/baidu_media/.."},
			},
		},
		{
			name: "baidupan 纯空白 file_name",
			req: WebhookFileRequest{
				SyncPathID:      spBaidu.ID,
				WebhookFileItem: WebhookFileItem{Path: "/baidu_media", FileName: "   "},
			},
		},
		{
			name: "openlist 纯空白 file_name",
			req: WebhookFileRequest{
				SyncPathID:      spOL.ID,
				WebhookFileItem: WebhookFileItem{Path: "/openlist_media", FileName: "   "},
			},
		},
		{
			name: "local 纯空白 file_name",
			req: WebhookFileRequest{
				SyncPathID:      spLocal.ID,
				WebhookFileItem: WebhookFileItem{Path: spLocal.RemotePath, FileName: "   "},
			},
		},
		{
			name: "115 file_name 含 NUL 字符",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				WebhookFileItem: WebhookFileItem{Path: "/remote", FileName: "bad\x00.mkv"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.SubmitWebhookFile(context.Background(), tc.req); err == nil {
				t.Fatalf("%s 必须被拒绝", tc.name)
			}
		})
	}
}

func TestWebhookServiceIdempotencyReplayRequestIDBatchConflictAndSingleIdemCrossDedup(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 单文件幂等重放必须返回原任务持久化的 request_id。
	f1, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "replay-file-k1",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/idem/alpha.mkv"},
	})
	if err != nil {
		t.Fatalf("首次单文件提交失败: %v", err)
	}
	f2, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "replay-file-k1",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/idem/alpha.mkv"},
	})
	if err != nil || f2.ReusedCount != 1 || f2.RequestID != f1.RequestID || f2.TaskIDs[0] != f1.TaskIDs[0] {
		t.Fatalf("单文件幂等重放应返回原 request_id: first=%+v second=%+v err=%v", f1, f2, err)
	}

	// 2. 带 Idempotency-Key 提交的活跃单文件任务在后续批量提交中也必须被跨单条/批量去重命中！
	batchCross, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/idem/alpha.mkv"},
			{RemotePath: "/remote/idem/beta.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("跨带 Idempotency-Key 单文件的批量提交失败: %v", err)
	}
	if !batchCross.Results[0].Reused || batchCross.Results[0].TaskID != f1.TaskIDs[0] {
		t.Fatalf("批量中的 alpha 应复用带 Idempotency-Key 的活跃单文件任务: %+v want=%d", batchCross.Results, f1.TaskIDs[0])
	}
	parentCross, err := models.GetStrmGenerationTaskByID(batchCross.ParentTaskID)
	if err != nil || parentCross.TotalItems != 1 {
		t.Fatalf("新批量父任务 TotalItems 应为 1（仅 beta），got=%+v err=%v", parentCross, err)
	}

	// 3. 批量 Idempotency-Key 相同 payload 重放返回原 request_id；不同 payload 冲突返回 ErrIdempotencyKeyConflict 且不破坏 TotalItems。
	b1, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "batch-idem-strict",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/b/1.mkv"},
			{RemotePath: "/remote/b/2.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("首次批量提交失败: %v", err)
	}
	b1Replay, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "batch-idem-strict",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/b/2.mkv"},
			{RemotePath: "/remote/b/1.mkv"},
		},
	})
	if err != nil || b1Replay.ParentTaskID != b1.ParentTaskID || b1Replay.RequestID != b1.RequestID || b1Replay.ReusedCount != 2 {
		t.Fatalf("批量幂等重放应返回原 request_id 与父子任务: first=%+v replay=%+v err=%v", b1, b1Replay, err)
	}

	// 冲突 payload（新增条目 / 不同条目 / 不同开关）必须被拒绝，且不能破坏原父任务 TotalItems 与子项。
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "batch-idem-strict",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/b/1.mkv"},
			{RemotePath: "/remote/b/2.mkv"},
			{RemotePath: "/remote/b/3.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("冲突批量 Idempotency-Key 应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: false,
		IdempotencyKey:      "batch-idem-strict",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/b/1.mkv"},
			{RemotePath: "/remote/b/2.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("开关不一致的批量 Idempotency-Key 应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	storedParent, err := models.GetStrmGenerationTaskByID(b1.ParentTaskID)
	if err != nil || storedParent.TotalItems != 2 {
		t.Fatalf("冲突请求后原父任务 TotalItems 应保持 2: %+v err=%v", storedParent, err)
	}
	storedChildren, err := models.GetStrmGenerationTasksByParentID(context.Background(), b1.ParentTaskID)
	if err != nil || len(storedChildren) != 2 {
		t.Fatalf("冲突请求不得向原父任务追加子项: len=%d err=%v", len(storedChildren), err)
	}

	// 4. 目录幂等重放也必须返回原 request_id。
	d1, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		DirectoryPath:  "/remote/dir-replay",
		IdempotencyKey: "dir-idem-replay",
	})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		DirectoryPath:  "/remote/dir-replay",
		IdempotencyKey: "dir-idem-replay",
	})
	if err != nil || d2.ReusedCount != 1 || d2.RequestID != d1.RequestID {
		t.Fatalf("目录幂等重放应返回原 request_id: first=%+v second=%+v err=%v", d1, d2, err)
	}
}

func TestWebhookServiceListUnboundSourceTypeAndPersistedCompletionStats(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]

	// 1. 创建独立（sync_path_id = 0）115 规则与任务，验证 ListStrmTasks(?source_type=115) 能命中并填充 source_type。
	rule := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      sp115.AccountId,
		Name:           "独立115列表测试",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/unbound_list",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	if err := db.Db.Create(rule).Error; err != nil {
		t.Fatal(err)
	}
	unboundRes, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(rule.ID),
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_list/u1.mkv"},
	})
	if err != nil {
		t.Fatalf("提交未绑定任务失败: %v", err)
	}
	list115, err := svc.ListStrmTasks(context.Background(), StrmTaskListQuery{
		Page:       1,
		PageSize:   20,
		SourceType: models.SourceType115,
	})
	if err != nil || list115.Total != 1 || list115.Items[0].ID != unboundRes.TaskIDs[0] || list115.Items[0].SourceType != models.SourceType115 {
		t.Fatalf("ListStrmTasks(source_type=115) 应包含未绑定 115 任务并回填 source_type: %+v err=%v", list115, err)
	}

	// 2. 单文件完成后校验 changed_items、new_meta_items、total_items、accepted_items 与 refresh_status="submitted"。
	account := &models.Account{}
	if err := db.Db.First(account, sp115.AccountId).Error; err != nil {
		t.Fatal(err)
	}
	genService := newTestGenerationService(t, sp115, account)
	genService.resolveStrmOwner = func(context.Context, *SyncStrm, *SyncFileCache, *generationDirectory) (bool, error) {
		return true, nil
	}
	genService.resolveRefreshTargets = func(sf *models.SyncFile) ([]models.EmbyRefreshTarget, error) {
		return []models.EmbyRefreshTarget{{
			MediaServerType:   models.MediaServerEmby,
			ServerID:          "srv-stats",
			TargetType:        models.EmbyRefreshTargetTypeLibrary,
			SyncPathID:        sf.SyncPathId,
			FallbackLibraryId: "lib-stats",
		}}, nil
	}
	genService.requestEmbyRefreshTargets = func(uint, []models.EmbyRefreshTarget) error { return nil }
	genService.processStrmFile = func(syncer *SyncStrm, file *SyncFileCache) error {
		return NewStrmWriter().WriteAtomic(file.GetLocalFilePath(syncer.TargetPath, syncer.SourcePath), "http://qms.local/115/url/video.mkv?pickcode=p-stats", file.MTime)
	}

	task, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  sp115.ID,
		AccountId:   account.ID,
		RefreshEmby: true,
		FileId:      "stats-file-1",
		ParentId:    "root-115",
		PickCode:    "p-stats",
		Path:        "/remote",
		FileName:    "stats.mkv",
		FileSize:    4096,
		Sha1:        "sha-stats",
		Mtime:       1700001000_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessPendingStrmGenerationTasks(context.Background(), genService, 10); err != nil {
		t.Fatalf("处理单文件任务失败: %v", err)
	}
	detail, err := svc.GetStrmTaskDetail(context.Background(), task.ID, StrmTaskDetailOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != models.StrmGenerationStatusCompleted ||
		detail.TotalItems != 1 || detail.AcceptedItems != 1 || detail.ChangedItems != 1 ||
		detail.RefreshStatus != "submitted" {
		t.Fatalf("单文件完成后统计与刷新状态异常: %+v", detail)
	}
}

func TestWebhookServiceIdempotencyConflictIsolationAndBatchChildOrder(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]

	// 1. 单文件（绑定同步目录）：同 Idempotency-Key 不同参数必须返回 ErrIdempotencyKeyConflict。
	f1, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:          sp115.ID,
		DownloadMeta:        false,
		RefreshMediaServers: false,
		IdempotencyKey:      "single-conflict-k1",
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/h4/one.mkv"},
	})
	if err != nil {
		t.Fatalf("首次单文件提交失败: %v", err)
	}
	conflictSingleCases := []struct {
		name string
		req  WebhookFileRequest
	}{
		{
			name: "不同文件路径",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				IdempotencyKey:  "single-conflict-k1",
				WebhookFileItem: WebhookFileItem{RemotePath: "/remote/h4/two.mkv"},
			},
		},
		{
			name: "不同 action",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				IdempotencyKey:  "single-conflict-k1",
				WebhookFileItem: WebhookFileItem{Action: WebhookFileActionDelete, RemotePath: "/remote/h4/one.mkv"},
			},
		},
		{
			name: "不同 download_meta",
			req: WebhookFileRequest{
				SyncPathID:      sp115.ID,
				DownloadMeta:    true,
				IdempotencyKey:  "single-conflict-k1",
				WebhookFileItem: WebhookFileItem{RemotePath: "/remote/h4/one.mkv"},
			},
		},
		{
			name: "不同 refresh_media_servers",
			req: WebhookFileRequest{
				SyncPathID:          sp115.ID,
				RefreshMediaServers: true,
				IdempotencyKey:      "single-conflict-k1",
				WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/h4/one.mkv"},
			},
		},
	}
	for _, tc := range conflictSingleCases {
		t.Run("single_"+tc.name, func(t *testing.T) {
			if _, err := svc.SubmitWebhookFile(context.Background(), tc.req); !errors.Is(err, ErrIdempotencyKeyConflict) {
				t.Fatalf("单文件 %s 应返回 ErrIdempotencyKeyConflict，got=%v", tc.name, err)
			}
		})
	}

	// 2. 活跃批量子任务顺序校验：先有带 Idempotency-Key 的活跃单文件任务 f1，再创建另一文件的活跃批量子任务，
	// 用同一 Idempotency-Key 请求该批量子文件时必须先触发 Idempotency-Key 冲突，而不能静默复用批量子任务。
	batchRes, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp115.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/h4/in-batch.mkv"},
		},
	})
	if err != nil || batchRes.AcceptedCount != 1 {
		t.Fatalf("批量提交失败: res=%+v err=%v", batchRes, err)
	}
	if _, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp115.ID,
		IdempotencyKey:  "single-conflict-k1",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/h4/in-batch.mkv"},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("命中活跃 Idempotency-Key 且参数不匹配时应先返回 ErrIdempotencyKeyConflict，而非复用批量子任务，got=%v", err)
	}
	// 确认原单文件任务仍可被相同参数重放。
	f1Replay, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp115.ID,
		IdempotencyKey:  "single-conflict-k1",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/h4/one.mkv"},
	})
	if err != nil || f1Replay.ReusedCount != 1 || f1Replay.TaskIDs[0] != f1.TaskIDs[0] {
		t.Fatalf("单文件相同参数重放应复用原任务: %+v err=%v", f1Replay, err)
	}

	// 3. 未绑定规则（sync_path_id = 0）幂等隔离：不同独立规则使用同一 Idempotency-Key 互不碰撞，同规则不同参数报 409。
	ruleA := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      sp115.AccountId,
		Name:           "未绑定规则A",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/unbound_a",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	ruleB := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      sp115.AccountId,
		Name:           "未绑定规则B",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/unbound_b",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	if err := db.Db.Create(ruleA).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(ruleB).Error; err != nil {
		t.Fatal(err)
	}
	resRuleA, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(ruleA.ID),
		IdempotencyKey:        "shared-unbound-key",
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_a/ep1.mkv"},
	})
	if err != nil || resRuleA.ReusedCount != 0 {
		t.Fatalf("未绑定规则 A 首次提交失败: res=%+v err=%v", resRuleA, err)
	}
	resRuleB, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(ruleB.ID),
		IdempotencyKey:        "shared-unbound-key",
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_b/ep1.mkv"},
	})
	if err != nil || resRuleB.ReusedCount != 0 || resRuleB.TaskIDs[0] == resRuleA.TaskIDs[0] {
		t.Fatalf("不同未绑定规则使用同一 Idempotency-Key 应独立建任务: ruleA=%+v ruleB=%+v err=%v", resRuleA, resRuleB, err)
	}
	// 同规则相同参数重放复用，不同参数报冲突。
	resRuleAReplay, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(ruleA.ID),
		IdempotencyKey:        "shared-unbound-key",
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_a/ep1.mkv"},
	})
	if err != nil || resRuleAReplay.ReusedCount != 1 || resRuleAReplay.TaskIDs[0] != resRuleA.TaskIDs[0] {
		t.Fatalf("未绑定规则 A 同参数重放应复用: %+v err=%v", resRuleAReplay, err)
	}
	if _, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(ruleA.ID),
		IdempotencyKey:        "shared-unbound-key",
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_a/ep2.mkv"},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("未绑定规则 A 同 Idempotency-Key 不同文件应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}

	// 4. 目录 Webhook：同 Idempotency-Key 不同参数必须返回 ErrIdempotencyKeyConflict。
	d1, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:          sp115.ID,
		DirectoryPath:       "/remote/h4-dir-a",
		DownloadMeta:        false,
		RefreshMediaServers: false,
		IdempotencyKey:      "dir-conflict-k1",
	})
	if err != nil || d1.AcceptedCount != 1 {
		t.Fatalf("目录首次提交失败: res=%+v err=%v", d1, err)
	}
	conflictDirCases := []struct {
		name string
		req  WebhookDirectoryRequest
	}{
		{
			name: "不同 directory_path",
			req: WebhookDirectoryRequest{
				SyncPathID:     sp115.ID,
				DirectoryPath:  "/remote/h4-dir-b",
				IdempotencyKey: "dir-conflict-k1",
			},
		},
		{
			name: "不同 directory_id",
			req: WebhookDirectoryRequest{
				SyncPathID:     sp115.ID,
				DirectoryID:    "cid-other",
				DirectoryPath:  "/remote/h4-dir-a",
				IdempotencyKey: "dir-conflict-k1",
			},
		},
		{
			name: "不同 download_meta",
			req: WebhookDirectoryRequest{
				SyncPathID:     sp115.ID,
				DirectoryPath:  "/remote/h4-dir-a",
				DownloadMeta:   true,
				IdempotencyKey: "dir-conflict-k1",
			},
		},
		{
			name: "不同 refresh_media_servers",
			req: WebhookDirectoryRequest{
				SyncPathID:          sp115.ID,
				DirectoryPath:       "/remote/h4-dir-a",
				RefreshMediaServers: true,
				IdempotencyKey:      "dir-conflict-k1",
			},
		},
	}
	for _, tc := range conflictDirCases {
		t.Run("dir_"+tc.name, func(t *testing.T) {
			if _, err := svc.SubmitWebhookDirectory(context.Background(), tc.req); !errors.Is(err, ErrIdempotencyKeyConflict) {
				t.Fatalf("目录 %s 应返回 ErrIdempotencyKeyConflict，got=%v", tc.name, err)
			}
		})
	}
}

func TestWebhookServiceUnboundRuleRejectsDownloadMeta(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]

	unboundRule := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      sp115.AccountId,
		Name:           "未绑定规则拒绝元数据下载",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/unbound_meta",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	boundRule := &models.DirectoryUploadRule{
		SyncPathId:     models.UintPtr(sp115.ID),
		AccountId:      sp115.AccountId,
		Name:           "绑定规则允许元数据下载",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/remote/bound_meta",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	if err := db.Db.Create(unboundRule).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(boundRule).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 未绑定规则 + download_meta=true 必须返回 validation.Error（HTTP 400 / INVALID_REQUEST）且不入队。
	_, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unboundRule.ID),
		DownloadMeta:          true,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_meta/movie.mkv"},
	})
	vErr, ok := errors.AsType[validation.Error](err)
	if !ok || vErr.Field != "download_meta" {
		t.Fatalf("未绑定规则开启 download_meta=true 应返回 download_meta validation.Error，got=%v", err)
	}
	var unboundCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("directory_upload_rule_id = ?", unboundRule.ID).Count(&unboundCount).Error; err != nil {
		t.Fatal(err)
	}
	if unboundCount != 0 {
		t.Fatalf("被拒绝的未绑定规则请求不应写入任务表，count=%d", unboundCount)
	}

	// 2. 未绑定规则 + download_meta=false 保持正常受理。
	unboundOK, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unboundRule.ID),
		DownloadMeta:          false,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/unbound_meta/movie.mkv"},
	})
	if err != nil || unboundOK.AcceptedCount != 1 {
		t.Fatalf("未绑定规则 download_meta=false 应正常受理: res=%+v err=%v", unboundOK, err)
	}

	// 3. 绑定同步目录的规则仍允许 download_meta=true。
	boundOK, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(boundRule.ID),
		DownloadMeta:          true,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/remote/bound_meta/movie.mkv"},
	})
	if err != nil || boundOK.AcceptedCount != 1 {
		t.Fatalf("绑定规则开启 download_meta=true 应正常受理: res=%+v err=%v", boundOK, err)
	}
	boundTask, err := models.GetStrmGenerationTaskByID(boundOK.TaskIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !boundTask.DownloadMeta || boundTask.SyncPathId != sp115.ID {
		t.Fatalf("绑定规则任务字段异常: %+v", boundTask)
	}
}

func TestWebhookServiceBatchIdempotencySnapshotIndependentOfExternalTaskState(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 先创建独立活跃单文件任务 A。
	standaloneA, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/r6/reused.mkv"},
	})
	if err != nil || len(standaloneA.TaskIDs) != 1 {
		t.Fatalf("创建独立单文件任务 A 失败: res=%+v err=%v", standaloneA, err)
	}

	// 2. 首次带 Idempotency-Key 提交批量 [A, B]：A 复用独立任务，B 创建为新父任务子项。
	firstBatch, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "r6-batch-snapshot-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r6/reused.mkv"},
			{RemotePath: "/remote/r6/new.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("首次批量提交失败: %v", err)
	}
	if firstBatch.ParentTaskID == 0 || firstBatch.AcceptedCount != 2 || firstBatch.ReusedCount != 1 {
		t.Fatalf("首次批量提交结果异常: %+v", firstBatch)
	}
	if !firstBatch.Results[0].Reused || firstBatch.Results[0].TaskID != standaloneA.TaskIDs[0] {
		t.Fatalf("条目 A 应复用独立任务 ID=%d，got=%+v", standaloneA.TaskIDs[0], firstBatch.Results[0])
	}
	childBID := firstBatch.Results[1].TaskID
	if firstBatch.Results[1].Reused || childBID == 0 || childBID == standaloneA.TaskIDs[0] {
		t.Fatalf("条目 B 应新建独立子任务，got=%+v", firstBatch.Results[1])
	}

	// 3. 将原复用的独立任务 A 推进到终态 completed（父任务及子任务 B 仍处于活跃态）。
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("id = ?", standaloneA.TaskIDs[0]).
		Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
		t.Fatalf("更新独立任务 A 为完成态失败: %v", err)
	}

	// 4. 相同 Idempotency-Key 重放（换序 [B, A]）必须依据首次快照成功返回原任务映射，不得误报 409。
	replay, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "r6-batch-snapshot-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r6/new.mkv"},
			{RemotePath: "/remote/r6/reused.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("原复用独立任务完成后同键重放不应失败，got=%v", err)
	}
	if replay.ParentTaskID != firstBatch.ParentTaskID || replay.RequestID != firstBatch.RequestID {
		t.Fatalf("重放应返回原父任务与原 request_id: first=%+v replay=%+v", firstBatch, replay)
	}
	if replay.AcceptedCount != 2 || replay.ReusedCount != 2 {
		t.Fatalf("重放计数异常: %+v", replay)
	}
	if replay.Results[0].TaskID != childBID || replay.Results[1].TaskID != standaloneA.TaskIDs[0] {
		t.Fatalf("重放任务 ID 映射不匹配: want=[%d,%d] got=%+v", childBID, standaloneA.TaskIDs[0], replay.Results)
	}

	// 5. 外部额外新建活跃独立单文件任务 C，再用同一 Idempotency-Key 提交不同成员集合必须严格返回 409。
	externalC, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/r6/external.mkv"},
	})
	if err != nil || len(externalC.TaskIDs) != 1 {
		t.Fatalf("创建外部活跃独立任务 C 失败: res=%+v err=%v", externalC, err)
	}
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "r6-batch-snapshot-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r6/reused.mkv"},
			{RemotePath: "/remote/r6/new.mkv"},
			{RemotePath: "/remote/r6/external.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("外部存在活跃独立任务时追加新成员的同键批量请求应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "r6-batch-snapshot-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r6/new.mkv"},
			{RemotePath: "/remote/r6/external.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("外部存在活跃独立任务时替换成员的同键批量请求应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
}

func TestWebhookServiceBatchPipeInPathNoCollision(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	key1 := canonicalWebhookItemKey(models.SourceType115, WebhookFileActionUpsert, WebhookFileItem{
		Path:     "/remote/film|cut",
		FileName: "x.mkv",
	})
	key2 := canonicalWebhookItemKey(models.SourceType115, WebhookFileActionUpsert, WebhookFileItem{
		Path:     "/remote/film",
		FileName: "cut|x.mkv",
	})
	if key1 == key2 {
		t.Fatalf("含竖线的不同路径/文件名不应产生相同 canonicalWebhookItemKey: %q", key1)
	}

	batchRes, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/film|cut/x.mkv"},
			{RemotePath: "/remote/film/cut|x.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("含竖线路径的批量提交失败: %v", err)
	}
	if batchRes.AcceptedCount != 2 || batchRes.ReusedCount != 0 || len(batchRes.TaskIDs) != 2 {
		t.Fatalf("两条含竖线路径应分别独立受理，不应发生批内去重碰撞: %+v", batchRes)
	}
	if batchRes.Results[0].TaskID == batchRes.Results[1].TaskID {
		t.Fatalf("两个不同文件不应复用同一个子任务 ID: %+v", batchRes.Results)
	}

	child0, err := models.GetStrmGenerationTaskByID(batchRes.Results[0].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	child1, err := models.GetStrmGenerationTaskByID(batchRes.Results[1].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if child0.Path != "/remote/film|cut" || child0.FileName != "x.mkv" {
		t.Fatalf("子任务 0 路径或文件名异常: path=%q name=%q", child0.Path, child0.FileName)
	}
	if child1.Path != "/remote/film" || child1.FileName != "cut|x.mkv" {
		t.Fatalf("子任务 1 路径或文件名异常: path=%q name=%q", child1.Path, child1.FileName)
	}

	// 反向顺序重放应命中同一父任务并映射回各自独立子任务。
	replay, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/film/cut|x.mkv"},
			{RemotePath: "/remote/film|cut/x.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("反向重放失败: %v", err)
	}
	if replay.ParentTaskID != batchRes.ParentTaskID || replay.ReusedCount != 2 {
		t.Fatalf("反向重放应复用原父任务: first=%+v replay=%+v", batchRes, replay)
	}
	if replay.Results[0].TaskID != child1.ID || replay.Results[1].TaskID != child0.ID {
		t.Fatalf("反向重放任务映射错误: want=[%d,%d] got=%+v", child1.ID, child0.ID, replay.Results)
	}
}

func TestWebhookServiceBatchItemNegativeSizeAndMtimeGranularRejection(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 混合有效项与负 file_size / 负 mtime：部分受理成功（HTTP 202）且逐项返回清晰错误。
	partial, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r8/neg-size.mkv", FileSize: -1},
			{RemotePath: "/remote/r8/valid.mkv", FileSize: 1024, Mtime: 1700000000_000},
			{RemotePath: "/remote/r8/neg-mtime.mkv", Mtime: -5},
		},
	})
	if err != nil {
		t.Fatalf("含合法项的批量提交应部分受理而非整批报错，got=%v", err)
	}
	if partial.AcceptedCount != 1 || partial.FailedCount != 2 || len(partial.TaskIDs) != 1 {
		t.Fatalf("部分受理统计异常: %+v", partial)
	}
	if partial.Results[0].Accepted || !strings.Contains(partial.Results[0].Error, "file_size") {
		t.Fatalf("负 file_size 项应逐项失败并返回清晰消息: %+v", partial.Results[0])
	}
	if !partial.Results[1].Accepted || partial.Results[1].TaskID == 0 {
		t.Fatalf("合法项应正常受理: %+v", partial.Results[1])
	}
	if partial.Results[2].Accepted || !strings.Contains(partial.Results[2].Error, "mtime") {
		t.Fatalf("负 mtime 项应逐项失败并返回清晰消息: %+v", partial.Results[2])
	}
	parent, err := models.GetStrmGenerationTaskByID(partial.ParentTaskID)
	if err != nil || parent.TotalItems != 1 {
		t.Fatalf("部分受理父任务 TotalItems 应为 1: parent=%+v err=%v", parent, err)
	}

	// 2. 全部条目均为负 file_size / 负 mtime：返回 WebhookBatchAllRejectedError（HTTP 422）。
	var beforeCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&beforeCount).Error; err != nil {
		t.Fatal(err)
	}
	_, err = svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/r8/all-bad-1.mkv", FileSize: -10},
			{RemotePath: "/remote/r8/all-bad-2.mkv", Mtime: -20},
		},
	})
	batchErr, ok := errors.AsType[*WebhookBatchAllRejectedError](err)
	if !ok {
		t.Fatalf("全批无效时应返回 *WebhookBatchAllRejectedError，got=%v", err)
	}
	if batchErr.Result.AcceptedCount != 0 || batchErr.Result.FailedCount != 2 || len(batchErr.Result.Results) != 2 {
		t.Fatalf("全批拒绝结果结构异常: %+v", batchErr.Result)
	}
	if !strings.Contains(batchErr.Result.Results[0].Error, "file_size") || !strings.Contains(batchErr.Result.Results[1].Error, "mtime") {
		t.Fatalf("全批拒绝逐项错误信息不清晰: %+v", batchErr.Result.Results)
	}
	var afterCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&afterCount).Error; err != nil {
		t.Fatal(err)
	}
	if afterCount != beforeCount {
		t.Fatalf("全批拒绝不应创建任何任务记录: before=%d after=%d", beforeCount, afterCount)
	}
}

func TestWebhookServiceIdempotencyKeyBindingOnReuseAndTerminalRelease(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 单文件：无键提交 A -> 键 K+A（复用 A 并原子绑定 K）-> 键 K+B 必须 409 -> A 终态后键 K+B 放行。
	singleA, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/a.mkv"},
	})
	if err != nil || singleA.ReusedCount != 0 {
		t.Fatalf("无键单文件 A 提交失败: res=%+v err=%v", singleA, err)
	}
	singleAWithKey, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "reuse-bind-single-k",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/a.mkv"},
	})
	if err != nil || singleAWithKey.ReusedCount != 1 || singleAWithKey.TaskIDs[0] != singleA.TaskIDs[0] || singleAWithKey.RequestID != singleA.RequestID {
		t.Fatalf("键 K+A 应复用原任务并保持 request_id: first=%+v withKey=%+v err=%v", singleA, singleAWithKey, err)
	}
	if _, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "reuse-bind-single-k",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/b.mkv"},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("复用后绑定的单文件键 K+B 应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", singleA.TaskIDs[0]).
		Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
		t.Fatal(err)
	}
	singleBAfterTerminal, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "reuse-bind-single-k",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/b.mkv"},
	})
	if err != nil || singleBAfterTerminal.ReusedCount != 0 || singleBAfterTerminal.TaskIDs[0] == singleA.TaskIDs[0] {
		t.Fatalf("关联任务终态后同键 K+B 应可正常新建任务: res=%+v err=%v", singleBAfterTerminal, err)
	}

	// 2. 单文件复用活跃批量子任务时也必须原子绑定键 K，随后同键 K+其他文件返回 409。
	batchForChild, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/reuse-bind/in-batch-1.mkv"},
			{RemotePath: "/remote/reuse-bind/in-batch-2.mkv"},
		},
	})
	if err != nil || batchForChild.AcceptedCount != 2 {
		t.Fatalf("批量前置提交失败: res=%+v err=%v", batchForChild, err)
	}
	childReuse, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "reuse-bind-child-k",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/in-batch-1.mkv"},
	})
	if err != nil || childReuse.ReusedCount != 1 || childReuse.TaskIDs[0] != batchForChild.Results[0].TaskID {
		t.Fatalf("单文件应复用活跃批量子任务: got=%+v want=%d err=%v", childReuse, batchForChild.Results[0].TaskID, err)
	}
	if _, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "reuse-bind-child-k",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/reuse-bind/other-after-child.mkv"},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("复用批量子任务后同键异参应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}

	// 3. 批量（有父任务）：无键批次 -> 键 K+同批次（乱序复用并绑定 K）-> 键 K+异批次返 409 -> 终态后同键放行。
	batchNoKey, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/reuse-bind/p1.mkv"},
			{RemotePath: "/remote/reuse-bind/p2.mkv"},
		},
	})
	if err != nil || batchNoKey.ParentTaskID == 0 {
		t.Fatalf("无键批量提交失败: res=%+v err=%v", batchNoKey, err)
	}
	batchBindKey, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "reuse-bind-batch-k",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/reuse-bind/p2.mkv"},
			{RemotePath: "/remote/reuse-bind/p1.mkv"},
		},
	})
	if err != nil || batchBindKey.ParentTaskID != batchNoKey.ParentTaskID || batchBindKey.ReusedCount != 2 || batchBindKey.RequestID != batchNoKey.RequestID {
		t.Fatalf("键 K+同批次应复用原父任务并绑定: first=%+v bind=%+v err=%v", batchNoKey, batchBindKey, err)
	}
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "reuse-bind-batch-k",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/reuse-bind/p1.mkv"},
			{RemotePath: "/remote/reuse-bind/p3.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("复用父任务后同键异批次应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("id = ? OR parent_task_id = ?", batchNoKey.ParentTaskID, batchNoKey.ParentTaskID).
		Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
		t.Fatal(err)
	}
	batchAfterTerminal, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "reuse-bind-batch-k",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/reuse-bind/p1.mkv"},
			{RemotePath: "/remote/reuse-bind/p3.mkv"},
		},
	})
	if err != nil || batchAfterTerminal.ParentTaskID == 0 || batchAfterTerminal.ParentTaskID == batchNoKey.ParentTaskID {
		t.Fatalf("批量任务终态后同键应可提交新批次: res=%+v err=%v", batchAfterTerminal, err)
	}

	// 4. 目录：无键目录 -> 键 K+同目录（复用并绑定 K）-> 键 K+异目录返 409 -> 终态后同键放行。
	dirNoKey, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:    sp.ID,
		DirectoryPath: "/remote/reuse-bind-dir-a",
	})
	if err != nil || dirNoKey.ReusedCount != 0 {
		t.Fatalf("无键目录提交失败: res=%+v err=%v", dirNoKey, err)
	}
	dirBindKey, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		DirectoryPath:  "/remote/reuse-bind-dir-a",
		IdempotencyKey: "reuse-bind-dir-k",
	})
	if err != nil || dirBindKey.ReusedCount != 1 || dirBindKey.TaskIDs[0] != dirNoKey.TaskIDs[0] || dirBindKey.RequestID != dirNoKey.RequestID {
		t.Fatalf("键 K+同目录应复用原任务并保持 request_id: first=%+v bind=%+v err=%v", dirNoKey, dirBindKey, err)
	}
	if _, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		DirectoryPath:  "/remote/reuse-bind-dir-b",
		IdempotencyKey: "reuse-bind-dir-k",
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("复用目录后同键异目录应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", dirNoKey.TaskIDs[0]).
		Update("status", models.StrmGenerationStatusCancelled).Error; err != nil {
		t.Fatal(err)
	}
	dirAfterTerminal, err := svc.SubmitWebhookDirectory(context.Background(), WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		DirectoryPath:  "/remote/reuse-bind-dir-b",
		IdempotencyKey: "reuse-bind-dir-k",
	})
	if err != nil || dirAfterTerminal.ReusedCount != 0 || dirAfterTerminal.TaskIDs[0] == dirNoKey.TaskIDs[0] {
		t.Fatalf("目录任务终态后同键应可提交新目录: res=%+v err=%v", dirAfterTerminal, err)
	}
}

func TestWebhookServiceFullReuseBatchQueryableReceiptIdempotencyAndLocalPathRejection(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	// 1. 混合有效项与 items[].local_path 的批量请求在领域层必须整批拒绝为 validation.Error 且不建任务。
	var beforeLocal int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&beforeLocal).Error; err != nil {
		t.Fatal(err)
	}
	_, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/good.mkv"},
			{RemotePath: "/remote/fr/bad.mkv", LocalPath: "/tmp/evil"},
		},
	})
	vErr, ok := errors.AsType[validation.Error](err)
	if !ok || vErr.Field != "items[1].local_path" {
		t.Fatalf("items[].local_path 应返回 items[1].local_path validation.Error，got=%v", err)
	}
	var afterLocal int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&afterLocal).Error; err != nil {
		t.Fatal(err)
	}
	if afterLocal != beforeLocal {
		t.Fatalf("被拒绝的 items[].local_path 请求不应写入任务表: before=%d after=%d", beforeLocal, afterLocal)
	}

	// 2. 独立提交 A、B（各自拥有不同 request_id）。
	soloA, err := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/fr/a.mkv"},
	})
	soloB, errB := svc.SubmitWebhookFile(context.Background(), WebhookFileRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/fr/b.mkv"},
	})
	if err != nil || errB != nil || soloA.RequestID == soloB.RequestID {
		t.Fatalf("独立提交 A/B 失败或 request_id 相同: A=%+v(%v) B=%+v(%v)", soloA, err, soloB, errB)
	}
	var countBeforeBatch int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countBeforeBatch).Error; err != nil {
		t.Fatal(err)
	}

	// 3. 无键批量提交 [A, B] 全复用：不建空父任务，持久化回执映射；乱序重提复用同一 request_id 不重复造行。
	fr1, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/a.mkv"},
			{RemotePath: "/remote/fr/b.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("全复用批量提交失败: %v", err)
	}
	if fr1.ReusedCount != 2 || fr1.ParentTaskID != 0 || fr1.RequestID == "" || fr1.RequestID == soloA.RequestID || fr1.RequestID == soloB.RequestID {
		t.Fatalf("全复用批量结果异常: %+v", fr1)
	}
	var countAfterBatch int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countAfterBatch).Error; err != nil {
		t.Fatal(err)
	}
	if countAfterBatch != countBeforeBatch {
		t.Fatalf("全复用批量不应创建空父任务: before=%d after=%d", countBeforeBatch, countAfterBatch)
	}

	fr2, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/b.mkv"},
			{RemotePath: "/remote/fr/a.mkv"},
		},
	})
	if err != nil || fr2.RequestID != fr1.RequestID || fr2.ReusedCount != 2 {
		t.Fatalf("无键重复提交全复用批次应复用同一 request_id: fr1=%+v fr2=%+v err=%v", fr1, fr2, err)
	}
	var receiptCount int64
	if err := db.Db.Model(&models.StrmWebhookRequest{}).Where("request_id = ?", fr1.RequestID).Count(&receiptCount).Error; err != nil {
		t.Fatal(err)
	}
	if receiptCount != 1 {
		t.Fatalf("无键重复提交全复用批次不应重复造行: count=%d", receiptCount)
	}

	// 4. 全复用批次绑定 Idempotency-Key K：复用同一 request_id，同键异批次返回 409。
	frWithKey, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "fr-idem-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/a.mkv"},
			{RemotePath: "/remote/fr/b.mkv"},
		},
	})
	if err != nil || frWithKey.RequestID != fr1.RequestID || frWithKey.ParentTaskID != 0 || frWithKey.ReusedCount != 2 {
		t.Fatalf("全复用批次带新键应复用原 request_id: fr1=%+v withKey=%+v err=%v", fr1, frWithKey, err)
	}
	if _, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "fr-idem-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/a.mkv"},
			{RemotePath: "/remote/fr/c.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("全复用批次绑定键 K 后同键异批次应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}

	// 5. 按全复用 request_id 查详情（含子任务汇总与明细）与列表。
	detailPending, err := svc.GetStrmTaskDetail(context.Background(), 0, StrmTaskDetailOptions{
		RequestID:       fr1.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("按全复用 request_id 查详情失败: %v", err)
	}
	if detailPending.ID != 0 || detailPending.RequestID != fr1.RequestID ||
		detailPending.TaskType != models.StrmGenerationTaskTypeBatchFiles ||
		detailPending.Status != models.StrmGenerationStatusWaitingChildren ||
		detailPending.TotalItems != 2 || detailPending.RefreshStatus != "pending" ||
		detailPending.ChildSummary == nil || detailPending.ChildSummary.Total != 2 || detailPending.ChildSummary.Pending != 2 ||
		len(detailPending.Children) != 2 {
		t.Fatalf("全复用批次活跃详情异常: %+v", detailPending)
	}

	listRes, err := svc.ListStrmTasks(context.Background(), StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: fr1.RequestID,
	})
	if err != nil || listRes.Total != 2 || len(listRes.Items) != 2 {
		t.Fatalf("按全复用 request_id 查列表应返回 2 条任务: %+v err=%v", listRes, err)
	}

	// 6. A、B 全部完成后：详情收敛为 completed + submitted，且原键 K 可被新批次重新使用。
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("id IN ?", []uint{soloA.TaskIDs[0], soloB.TaskIDs[0]}).
		Updates(map[string]any{
			"status":            models.StrmGenerationStatusCompleted,
			"accepted_items":    1,
			"changed_items":     1,
			"refresh_submitted": true,
		}).Error; err != nil {
		t.Fatal(err)
	}
	detailDone, err := svc.GetStrmTaskDetail(context.Background(), 0, StrmTaskDetailOptions{
		RequestID:       fr1.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("完成后查全复用批次详情失败: %v", err)
	}
	if detailDone.Status != models.StrmGenerationStatusCompleted ||
		detailDone.AcceptedItems != 2 || detailDone.ChangedItems != 2 ||
		detailDone.RefreshStatus != "submitted" ||
		detailDone.ChildSummary == nil || detailDone.ChildSummary.Completed != 2 {
		t.Fatalf("完成后全复用批次聚合状态异常: %+v", detailDone)
	}

	afterDone, err := svc.SubmitWebhookFileBatch(context.Background(), WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "fr-idem-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/fr/a.mkv"},
			{RemotePath: "/remote/fr/c.mkv"},
		},
	})
	if err != nil || afterDone.AcceptedCount != 2 || afterDone.ParentTaskID == 0 {
		t.Fatalf("全复用关联任务全部终态后同键应可提交新批次: res=%+v err=%v", afterDone, err)
	}
}

func TestWebhookServiceFullReuseBatchMixedAndSingleEmptyRequestID(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]
	ctx := context.Background()

	assertIDSet := func(t *testing.T, label string, got []uint, want []uint) {
		t.Helper()
		g := slices.Clone(got)
		w := slices.Clone(want)
		slices.Sort(g)
		slices.Sort(w)
		if !slices.Equal(g, w) {
			t.Fatalf("%s 任务 ID 集合不匹配: got=%v want=%v", label, g, w)
		}
	}

	// 1. 混合复用：1 条 Webhook 任务（带 request_id）+ 1 条 upload_completed 非 Webhook 任务（空 request_id），
	// 先不带 Idempotency-Key、再带 Idempotency-Key 提交，均必须走虚拟批次且绝不污染原单文件 request_id。
	soloA, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/mix/a.mkv"},
	})
	if err != nil || soloA.RequestID == "" || len(soloA.TaskIDs) != 1 {
		t.Fatalf("提交单文件 Webhook 任务 A 失败: res=%+v err=%v", soloA, err)
	}
	taskB, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceUploadCompleted,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  sp.ID,
		AccountId:   sp.AccountId,
		RequestId:   "",
		RefreshEmby: true,
		Path:        "/remote/mix",
		FileName:    "b.mkv",
		Status:      models.StrmGenerationStatusPending,
	})
	if err != nil || taskB.ID == 0 || taskB.RequestId != "" {
		t.Fatalf("创建非 Webhook 活跃任务 B 失败: task=%+v err=%v", taskB, err)
	}

	var countBefore int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countBefore).Error; err != nil {
		t.Fatal(err)
	}

	mixNoKey, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/mix/a.mkv"},
			{RemotePath: "/remote/mix/b.mkv"},
		},
	})
	if err != nil {
		t.Fatalf("混合全复用批量提交（无键）失败: %v", err)
	}
	if mixNoKey.ParentTaskID != 0 || mixNoKey.AcceptedCount != 2 || mixNoKey.ReusedCount != 2 ||
		mixNoKey.RequestID == "" || mixNoKey.RequestID == soloA.RequestID {
		t.Fatalf("混合全复用批量（无键）必须生成独立虚拟批次 request_id: soloA=%+v mix=%+v", soloA, mixNoKey)
	}
	if mixNoKey.Results[0].TaskID != soloA.TaskIDs[0] || !mixNoKey.Results[0].Reused ||
		mixNoKey.Results[1].TaskID != taskB.ID || !mixNoKey.Results[1].Reused {
		t.Fatalf("混合全复用批量条目映射异常: %+v", mixNoKey.Results)
	}

	var countAfter int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countAfter).Error; err != nil {
		t.Fatal(err)
	}
	if countAfter != countBefore {
		t.Fatalf("混合全复用批量不应创建空父任务: before=%d after=%d", countBefore, countAfter)
	}

	wantPairIDs := []uint{soloA.TaskIDs[0], taskB.ID}
	detailMix, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       mixNoKey.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("按混合全复用虚拟批次 request_id 查详情失败: %v", err)
	}
	if detailMix.ID != 0 || detailMix.RequestID != mixNoKey.RequestID ||
		detailMix.TaskType != models.StrmGenerationTaskTypeBatchFiles ||
		detailMix.TotalItems != 2 || detailMix.ChildSummary == nil ||
		detailMix.ChildSummary.Total != 2 || detailMix.ChildSummary.Pending != 2 ||
		len(detailMix.Children) != 2 {
		t.Fatalf("混合全复用虚拟批次详情异常: %+v", detailMix)
	}
	assertIDSet(t, "混合虚拟批次详情 children", []uint{detailMix.Children[0].ID, detailMix.Children[1].ID}, wantPairIDs)

	listMix, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: mixNoKey.RequestID,
	})
	if err != nil || listMix.Total != 2 || len(listMix.Items) != 2 {
		t.Fatalf("按混合全复用虚拟批次 request_id 查列表应返回 2 条任务: %+v err=%v", listMix, err)
	}
	assertIDSet(t, "混合虚拟批次列表", []uint{listMix.Items[0].ID, listMix.Items[1].ID}, wantPairIDs)

	// 验证原单文件 soloA.RequestID 详情与列表均未被污染。
	detailSoloA, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       soloA.RequestID,
		IncludeChildren: true,
	})
	if err != nil || detailSoloA.ID != soloA.TaskIDs[0] || detailSoloA.TaskType != models.StrmGenerationTaskTypeFile || len(detailSoloA.Children) != 0 {
		t.Fatalf("原单文件 soloA 详情被污染: %+v err=%v", detailSoloA, err)
	}
	listSoloA, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: soloA.RequestID,
	})
	if err != nil || listSoloA.Total != 1 || len(listSoloA.Items) != 1 || listSoloA.Items[0].ID != soloA.TaskIDs[0] {
		t.Fatalf("原单文件 soloA 列表被污染: %+v err=%v", listSoloA, err)
	}

	// 同组合带 Idempotency-Key 乱序重提：复用同一虚拟批次 request_id，绑定幂等键且仍不污染 soloA。
	mixWithKey, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "mix-full-reuse-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/mix/b.mkv"},
			{RemotePath: "/remote/mix/a.mkv"},
		},
	})
	if err != nil || mixWithKey.RequestID != mixNoKey.RequestID || mixWithKey.RequestID == soloA.RequestID ||
		mixWithKey.ParentTaskID != 0 || mixWithKey.ReusedCount != 2 {
		t.Fatalf("混合全复用批量带键提交异常: noKey=%+v withKey=%+v err=%v", mixNoKey, mixWithKey, err)
	}
	if mixWithKey.Results[0].TaskID != taskB.ID || mixWithKey.Results[1].TaskID != soloA.TaskIDs[0] {
		t.Fatalf("混合全复用批量带键映射错位: %+v", mixWithKey.Results)
	}
	if _, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "mix-full-reuse-k1",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/mix/a.mkv"},
			{RemotePath: "/remote/mix/other.mkv"},
		},
	}); !errors.Is(err, ErrIdempotencyKeyConflict) {
		t.Fatalf("混合全复用批量绑定幂等键后异参应返回 ErrIdempotencyKeyConflict，got=%v", err)
	}

	// 2. 首次即带 Idempotency-Key 提交混合全复用批次（Webhook 任务 C + upload_completed 空 request_id 任务 D）。
	soloC, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/mix/c.mkv"},
	})
	if err != nil || soloC.RequestID == "" {
		t.Fatalf("提交单文件 Webhook 任务 C 失败: res=%+v err=%v", soloC, err)
	}
	taskD, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceUploadCompleted,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  sp.ID,
		AccountId:   sp.AccountId,
		RequestId:   "",
		RefreshEmby: true,
		Path:        "/remote/mix",
		FileName:    "d.mkv",
		Status:      models.StrmGenerationStatusPending,
	})
	if err != nil || taskD.ID == 0 {
		t.Fatalf("创建非 Webhook 活跃任务 D 失败: task=%+v err=%v", taskD, err)
	}
	mixDirectKey, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID:          sp.ID,
		RefreshMediaServers: true,
		IdempotencyKey:      "mix-direct-key-k2",
		Items: []WebhookFileItem{
			{RemotePath: "/remote/mix/c.mkv"},
			{RemotePath: "/remote/mix/d.mkv"},
		},
	})
	if err != nil || mixDirectKey.ParentTaskID != 0 || mixDirectKey.ReusedCount != 2 ||
		mixDirectKey.RequestID == "" || mixDirectKey.RequestID == soloC.RequestID {
		t.Fatalf("首次带键混合全复用批量应生成独立虚拟批次 request_id: soloC=%+v mix=%+v err=%v", soloC, mixDirectKey, err)
	}
	wantCD := []uint{soloC.TaskIDs[0], taskD.ID}
	detailCD, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       mixDirectKey.RequestID,
		IncludeChildren: true,
	})
	if err != nil || detailCD.TotalItems != 2 || len(detailCD.Children) != 2 {
		t.Fatalf("首次带键混合全复用虚拟批次详情异常: %+v err=%v", detailCD, err)
	}
	assertIDSet(t, "首次带键混合详情 children", []uint{detailCD.Children[0].ID, detailCD.Children[1].ID}, wantCD)

	listCD, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: mixDirectKey.RequestID,
	})
	if err != nil || listCD.Total != 2 || len(listCD.Items) != 2 {
		t.Fatalf("首次带键混合全复用虚拟批次列表异常: %+v err=%v", listCD, err)
	}
	assertIDSet(t, "首次带键混合列表", []uint{listCD.Items[0].ID, listCD.Items[1].ID}, wantCD)

	detailSoloC, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       soloC.RequestID,
		IncludeChildren: true,
	})
	if err != nil || detailSoloC.ID != soloC.TaskIDs[0] || detailSoloC.TaskType != models.StrmGenerationTaskTypeFile {
		t.Fatalf("原单文件 soloC 详情被污染: %+v err=%v", detailSoloC, err)
	}
	listSoloC, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: soloC.RequestID,
	})
	if err != nil || listSoloC.Total != 1 || listSoloC.Items[0].ID != soloC.TaskIDs[0] {
		t.Fatalf("原单文件 soloC 列表被污染: %+v err=%v", listSoloC, err)
	}

	// 3. 仅 1 条非 Webhook 任务（RequestId == ""）被批量全复用时，必须持久化虚拟批次 request_id 供查询不返 404。
	taskOnlyEmpty, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:     models.StrmGenerationSourceUploadCompleted,
		TaskType:   models.StrmGenerationTaskTypeFile,
		SyncPathId: sp.ID,
		AccountId:  sp.AccountId,
		RequestId:  "",
		Path:       "/remote/mix",
		FileName:   "only-empty.mkv",
		Status:     models.StrmGenerationStatusPending,
	})
	if err != nil || taskOnlyEmpty.ID == 0 || taskOnlyEmpty.RequestId != "" {
		t.Fatalf("创建单条非 Webhook 活跃任务失败: task=%+v err=%v", taskOnlyEmpty, err)
	}
	singleEmptyBatch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items:      []WebhookFileItem{{RemotePath: "/remote/mix/only-empty.mkv"}},
	})
	if err != nil || singleEmptyBatch.ParentTaskID != 0 || singleEmptyBatch.ReusedCount != 1 ||
		singleEmptyBatch.RequestID == "" || singleEmptyBatch.TaskIDs[0] != taskOnlyEmpty.ID {
		t.Fatalf("单条空 request_id 非 Webhook 全复用批量异常: %+v err=%v", singleEmptyBatch, err)
	}
	detailOnlyEmpty, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       singleEmptyBatch.RequestID,
		IncludeChildren: true,
	})
	if err != nil || detailOnlyEmpty.ID != 0 || detailOnlyEmpty.TotalItems != 1 ||
		detailOnlyEmpty.ChildSummary == nil || detailOnlyEmpty.ChildSummary.Total != 1 ||
		len(detailOnlyEmpty.Children) != 1 || detailOnlyEmpty.Children[0].ID != taskOnlyEmpty.ID {
		t.Fatalf("单条空 request_id 全复用虚拟批次查详情不应 404 且应含该任务: %+v err=%v", detailOnlyEmpty, err)
	}
	listOnlyEmpty, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: singleEmptyBatch.RequestID,
	})
	if err != nil || listOnlyEmpty.Total != 1 || len(listOnlyEmpty.Items) != 1 || listOnlyEmpty.Items[0].ID != taskOnlyEmpty.ID {
		t.Fatalf("单条空 request_id 全复用虚拟批次查列表异常: %+v err=%v", listOnlyEmpty, err)
	}
	singleEmptyBatch2, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items:      []WebhookFileItem{{RemotePath: "/remote/mix/only-empty.mkv"}},
	})
	if err != nil || singleEmptyBatch2.RequestID != singleEmptyBatch.RequestID {
		t.Fatalf("重复提交单条空 request_id 全复用批次应复用同一虚拟 request_id: first=%+v second=%+v err=%v", singleEmptyBatch, singleEmptyBatch2, err)
	}
	var onlyEmptyReceiptCount int64
	if err := db.Db.Model(&models.StrmWebhookRequest{}).Where("request_id = ?", singleEmptyBatch.RequestID).Count(&onlyEmptyReceiptCount).Error; err != nil {
		t.Fatal(err)
	}
	if onlyEmptyReceiptCount != 1 {
		t.Fatalf("单条空 request_id 重复全复用不应重复写入回执行: count=%d", onlyEmptyReceiptCount)
	}
}

func TestWebhookServiceVirtualBatchReceiptFiltersAndTerminalAggregations(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp115 := paths[models.SourceType115]
	spBaidu := paths[models.SourceTypeBaiduPan]
	ctx := context.Background()

	// 1. 构造 2 条独立活跃任务与对应的虚拟全复用批次。
	soloA, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:          sp115.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/vfilter/a.mkv"},
	})
	soloB, errB := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:          sp115.ID,
		RefreshMediaServers: true,
		WebhookFileItem:     WebhookFileItem{RemotePath: "/remote/vfilter/b.mkv"},
	})
	if err != nil || errB != nil {
		t.Fatalf("准备独立任务失败: errA=%v errB=%v", err, errB)
	}
	virtualBatch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID:          sp115.ID,
		RefreshMediaServers: true,
		Items: []WebhookFileItem{
			{RemotePath: "/remote/vfilter/a.mkv"},
			{RemotePath: "/remote/vfilter/b.mkv"},
		},
	})
	if err != nil || virtualBatch.ParentTaskID != 0 || virtualBatch.RequestID == "" {
		t.Fatalf("构造虚拟全复用批次失败: res=%+v err=%v", virtualBatch, err)
	}

	// 构造同 sync_path 的无关任务、真实批量父子任务以及其他 sync_path 任务，用于锁死 SQL 括号优先级。
	other115, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:      sp115.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/vfilter/unrelated.mkv"},
	})
	realBatch, errRB := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID: sp115.ID,
		Items:      []WebhookFileItem{{RemotePath: "/remote/vfilter/real-child.mkv"}},
	})
	otherBaidu, errOB := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:      spBaidu.ID,
		WebhookFileItem: WebhookFileItem{RemotePath: "/baidu_media/vfilter/other.mkv"},
	})
	if err != nil || errRB != nil || errOB != nil || realBatch.ParentTaskID == 0 {
		t.Fatalf("构造对照任务失败: err1=%v errRB=%v errOB=%v realBatch=%+v", err, errRB, errOB, realBatch)
	}

	// 2. 场景 A：部分 failed（soloA=completed, soloB=failed），同时将无关任务也置为 failed。
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", soloA.TaskIDs[0]).Updates(map[string]any{
		"status":            models.StrmGenerationStatusCompleted,
		"accepted_items":    1,
		"changed_items":     1,
		"refresh_submitted": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id = ?", soloB.TaskIDs[0]).Updates(map[string]any{
		"status":       models.StrmGenerationStatusFailed,
		"failed_items": 1,
		"last_error":   "upstream failed access_token=secret-batch-token",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("id IN ?", []uint{other115.TaskIDs[0], otherBaidu.TaskIDs[0]}).
		Update("status", models.StrmGenerationStatusFailed).Error; err != nil {
		t.Fatal(err)
	}

	// 2a. ListStrmTasks 在虚拟批次 request_id 下联合 status / sync_path_id / parent_task_id 筛选。
	listFailed, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: virtualBatch.RequestID,
		Status:    models.StrmGenerationStatusFailed,
	})
	if err != nil || listFailed.Total != 1 || len(listFailed.Items) != 1 || listFailed.Items[0].ID != soloB.TaskIDs[0] {
		t.Fatalf("虚拟批次 request_id + status=failed 筛选异常: %+v err=%v", listFailed, err)
	}
	listCompleted, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: virtualBatch.RequestID,
		Status:    models.StrmGenerationStatusCompleted,
	})
	if err != nil || listCompleted.Total != 1 || len(listCompleted.Items) != 1 || listCompleted.Items[0].ID != soloA.TaskIDs[0] {
		t.Fatalf("虚拟批次 request_id + status=completed 筛选异常: %+v err=%v", listCompleted, err)
	}
	listCancelled, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:      1,
		PageSize:  20,
		RequestID: virtualBatch.RequestID,
		Status:    models.StrmGenerationStatusCancelled,
	})
	if err != nil || listCancelled.Total != 0 || len(listCancelled.Items) != 0 {
		t.Fatalf("虚拟批次 request_id + status=cancelled 应为空: %+v err=%v", listCancelled, err)
	}
	listMatchSyncPath, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:       1,
		PageSize:   20,
		RequestID:  virtualBatch.RequestID,
		SyncPathID: sp115.ID,
	})
	if err != nil || listMatchSyncPath.Total != 2 || len(listMatchSyncPath.Items) != 2 {
		t.Fatalf("虚拟批次 request_id + 匹配 sync_path_id 应返回 2 条: %+v err=%v", listMatchSyncPath, err)
	}
	listOtherSyncPath, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:       1,
		PageSize:   20,
		RequestID:  virtualBatch.RequestID,
		SyncPathID: spBaidu.ID,
	})
	if err != nil || listOtherSyncPath.Total != 0 || len(listOtherSyncPath.Items) != 0 {
		t.Fatalf("虚拟批次 request_id + 其他 sync_path_id 必须为 0（防 OR 括号优先级泄漏）: %+v err=%v", listOtherSyncPath, err)
	}
	listOtherParent, err := svc.ListStrmTasks(ctx, StrmTaskListQuery{
		Page:         1,
		PageSize:     20,
		RequestID:    virtualBatch.RequestID,
		ParentTaskID: realBatch.ParentTaskID,
	})
	if err != nil || listOtherParent.Total != 0 || len(listOtherParent.Items) != 0 {
		t.Fatalf("虚拟批次 request_id + 其他 parent_task_id 必须为 0（防 OR 括号优先级泄漏）: %+v err=%v", listOtherParent, err)
	}

	// 2b. 部分 failed 聚合详情断言（含脱敏错误信息与刷新状态）。
	detailPartialFailed, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       virtualBatch.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("部分 failed 虚拟批次查详情失败: %v", err)
	}
	if detailPartialFailed.Status != models.StrmGenerationStatusFailed ||
		detailPartialFailed.TotalItems != 2 || detailPartialFailed.AcceptedItems != 1 ||
		detailPartialFailed.FailedItems != 1 || detailPartialFailed.SkippedItems != 0 ||
		detailPartialFailed.ChangedItems != 1 || detailPartialFailed.RefreshStatus != "skipped" ||
		detailPartialFailed.ErrorMessage == "" || strings.Contains(detailPartialFailed.ErrorMessage, "secret-batch-token") ||
		detailPartialFailed.ChildSummary == nil || detailPartialFailed.ChildSummary.Total != 2 ||
		detailPartialFailed.ChildSummary.Completed != 1 || detailPartialFailed.ChildSummary.Failed != 1 ||
		len(detailPartialFailed.Children) != 2 {
		t.Fatalf("部分 failed 虚拟批次聚合详情异常: %+v", detailPartialFailed)
	}

	// 3. 场景 B：全 cancelled 聚合详情断言。
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("id IN ?", []uint{soloA.TaskIDs[0], soloB.TaskIDs[0]}).
		Updates(map[string]any{
			"status":         models.StrmGenerationStatusCancelled,
			"accepted_items": 0,
			"failed_items":   0,
			"skipped_items":  0,
			"changed_items":  0,
			"last_error":     "",
		}).Error; err != nil {
		t.Fatal(err)
	}
	detailAllCancelled, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       virtualBatch.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("全 cancelled 虚拟批次查详情失败: %v", err)
	}
	if detailAllCancelled.Status != models.StrmGenerationStatusCancelled ||
		detailAllCancelled.TotalItems != 2 || detailAllCancelled.AcceptedItems != 0 ||
		detailAllCancelled.FailedItems != 0 || detailAllCancelled.SkippedItems != 0 ||
		detailAllCancelled.ErrorMessage != "所有子任务均已取消" ||
		detailAllCancelled.RefreshStatus != "skipped" ||
		detailAllCancelled.ChildSummary == nil || detailAllCancelled.ChildSummary.Total != 2 ||
		detailAllCancelled.ChildSummary.Cancelled != 2 || len(detailAllCancelled.Children) != 2 {
		t.Fatalf("全 cancelled 虚拟批次聚合详情异常: %+v", detailAllCancelled)
	}

	// 4. 场景 C：全 skipped 聚合详情断言。
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("id IN ?", []uint{soloA.TaskIDs[0], soloB.TaskIDs[0]}).
		Updates(map[string]any{
			"status":        models.StrmGenerationStatusSkipped,
			"skipped_items": 1,
			"skip_reason":   "规则排除",
		}).Error; err != nil {
		t.Fatal(err)
	}
	detailAllSkipped, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{
		RequestID:       virtualBatch.RequestID,
		IncludeChildren: true,
	})
	if err != nil {
		t.Fatalf("全 skipped 虚拟批次查详情失败: %v", err)
	}
	if detailAllSkipped.Status != models.StrmGenerationStatusSkipped ||
		detailAllSkipped.TotalItems != 2 || detailAllSkipped.AcceptedItems != 0 ||
		detailAllSkipped.FailedItems != 0 || detailAllSkipped.SkippedItems != 2 ||
		detailAllSkipped.SkipReason != "所有子项均已跳过" ||
		detailAllSkipped.RefreshStatus != "skipped" ||
		detailAllSkipped.ChildSummary == nil || detailAllSkipped.ChildSummary.Total != 2 ||
		detailAllSkipped.ChildSummary.Skipped != 2 || len(detailAllSkipped.Children) != 2 {
		t.Fatalf("全 skipped 虚拟批次聚合详情异常: %+v", detailAllSkipped)
	}
}

func TestWebhookServiceConcurrentIdempotencyKeyCollisionAndOrphanCleanup(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]
	ctx := context.Background()

	var notifyCount atomic.Int64
	svc.notify = func() {
		notifyCount.Add(1)
	}

	// 1. 确定性复现 Minor-1 并发撞车分支：本事务刚新建单文件任务后，BindStrmWebhookRequest 发现并发先行绑定指向另一活跃任务（如批量子任务），
	// 必须在同一事务内删除孤儿任务且不误触发 notify。
	const raceCallbackName = "test:webhook_file_idem_race_orphan"
	var injected atomic.Bool
	var winnerTaskID atomic.Uint64
	if err := db.Db.Callback().Create().Before("gorm:create").Register(raceCallbackName, func(cbDB *gorm.DB) {
		if cbDB.Statement == nil {
			return
		}
		table := cbDB.Statement.Table
		if table == "" && cbDB.Statement.Schema != nil {
			table = cbDB.Statement.Schema.Table
		}
		if table != "strm_webhook_requests" {
			return
		}
		rec, ok := cbDB.Statement.Dest.(*models.StrmWebhookRequest)
		if !ok || rec.Scope != "file" || rec.IdempotencyHash == "" {
			return
		}
		if !injected.CompareAndSwap(false, true) {
			return
		}
		sess := cbDB.Session(&gorm.Session{NewDB: true})
		winnerTask := &models.StrmGenerationTask{
			Source:       models.StrmGenerationSourceWebhook,
			TaskType:     models.StrmGenerationTaskTypeFile,
			ParentTaskId: 77777,
			SyncPathId:   rec.SyncPathId,
			AccountId:    rec.AccountId,
			RequestId:    "strm_race_winner",
			Path:         "/remote/race-orphan",
			FileName:     "target.mkv",
			Status:       models.StrmGenerationStatusPending,
			RequestHash:  "race-winner-child-hash",
		}
		if err := sess.Create(winnerTask).Error; err != nil {
			_ = cbDB.AddError(err)
			return
		}
		winnerTaskID.Store(uint64(winnerTask.ID))
		winnerReq := &models.StrmWebhookRequest{
			RequestId:       "strm_race_winner",
			IdempotencyHash: rec.IdempotencyHash,
			Scope:           "file",
			SyncPathId:      rec.SyncPathId,
			AccountId:       rec.AccountId,
			DownloadMeta:    rec.DownloadMeta,
			RefreshEmby:     rec.RefreshEmby,
			ContentHash:     rec.ContentHash,
		}
		winnerReq.SetTaskIDs([]uint{winnerTask.ID})
		if err := sess.Create(winnerReq).Error; err != nil {
			_ = cbDB.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	var removeRaceCallbackOnce sync.Once
	removeRaceCallback := func() {
		removeRaceCallbackOnce.Do(func() {
			_ = db.Db.Callback().Create().Remove(raceCallbackName)
		})
	}
	t.Cleanup(removeRaceCallback)

	orphanRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:      sp.ID,
		IdempotencyKey:  "race-orphan-k1",
		WebhookFileItem: WebhookFileItem{RemotePath: "/remote/race-orphan/target.mkv"},
	})
	removeRaceCallback()
	if err != nil {
		t.Fatalf("模拟并发撞车 SubmitWebhookFile 失败: %v", err)
	}
	wantWinnerID := uint(winnerTaskID.Load())
	if !injected.Load() || wantWinnerID == 0 {
		t.Fatal("测试前置并发撞车注入未触发")
	}
	if orphanRes.TaskIDs[0] != wantWinnerID || orphanRes.RequestID != "strm_race_winner" ||
		orphanRes.ReusedCount != 1 || !orphanRes.Results[0].Reused {
		t.Fatalf("并发撞车应返回先行绑定的任务与 request_id 并标记复用: got=%+v wantTaskID=%d", orphanRes, wantWinnerID)
	}
	if notifyCount.Load() != 0 {
		t.Fatalf("并发撞车回退复用时不应触发 notify，got=%d", notifyCount.Load())
	}
	var raceTasks []models.StrmGenerationTask
	if err := db.Db.Where("path = ? AND file_name = ?", "/remote/race-orphan", "target.mkv").Find(&raceTasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(raceTasks) != 1 || raceTasks[0].ID != wantWinnerID {
		t.Fatalf("本事务新建的孤儿任务未被清理: rows=%+v wantOnlyID=%d", raceTasks, wantWinnerID)
	}

	// 1b. 确定性复现目录触发 Idempotency-Key 并发撞车分支：本事务刚新建目录扫描任务后，
	// BindStrmWebhookRequest 命中并发先行绑定，必须删除本事务新建的孤儿目录任务且不误触发 notify。
	notifyCount.Store(0)
	const dirRaceCallbackName = "test:webhook_dir_idem_race_orphan"
	var dirInjected atomic.Bool
	var dirWinnerTaskID atomic.Uint64
	if err := db.Db.Callback().Create().Before("gorm:create").Register(dirRaceCallbackName, func(cbDB *gorm.DB) {
		if cbDB.Statement == nil {
			return
		}
		table := cbDB.Statement.Table
		if table == "" && cbDB.Statement.Schema != nil {
			table = cbDB.Statement.Schema.Table
		}
		if table != "strm_webhook_requests" {
			return
		}
		rec, ok := cbDB.Statement.Dest.(*models.StrmWebhookRequest)
		if !ok || rec.Scope != "directory" || rec.IdempotencyHash == "" {
			return
		}
		if !dirInjected.CompareAndSwap(false, true) {
			return
		}
		sess := cbDB.Session(&gorm.Session{NewDB: true})
		winnerTask := &models.StrmGenerationTask{
			Source:        models.StrmGenerationSourceWebhook,
			TaskType:      models.StrmGenerationTaskTypeDirectoryScan,
			SyncPathId:    rec.SyncPathId,
			AccountId:     rec.AccountId,
			RequestId:     "strm_dir_race_winner",
			DirectoryPath: "/remote/race-orphan-dir",
			Status:        models.StrmGenerationStatusPending,
			RequestHash:   "dir-race-winner-other-hash",
		}
		if err := sess.Create(winnerTask).Error; err != nil {
			_ = cbDB.AddError(err)
			return
		}
		dirWinnerTaskID.Store(uint64(winnerTask.ID))
		winnerReq := &models.StrmWebhookRequest{
			RequestId:       "strm_dir_race_winner",
			IdempotencyHash: rec.IdempotencyHash,
			Scope:           "directory",
			SyncPathId:      rec.SyncPathId,
			AccountId:       rec.AccountId,
			DownloadMeta:    rec.DownloadMeta,
			RefreshEmby:     rec.RefreshEmby,
			ContentHash:     rec.ContentHash,
			ParentTaskId:    winnerTask.ID,
		}
		winnerReq.SetTaskIDs([]uint{winnerTask.ID})
		if err := sess.Create(winnerReq).Error; err != nil {
			_ = cbDB.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	var removeDirRaceCallbackOnce sync.Once
	removeDirRaceCallback := func() {
		removeDirRaceCallbackOnce.Do(func() {
			_ = db.Db.Callback().Create().Remove(dirRaceCallbackName)
		})
	}
	t.Cleanup(removeDirRaceCallback)

	dirOrphanRes, err := svc.SubmitWebhookDirectory(ctx, WebhookDirectoryRequest{
		SyncPathID:     sp.ID,
		IdempotencyKey: "dir-race-orphan-k1",
		DirectoryPath:  "/remote/race-orphan-dir",
	})
	removeDirRaceCallback()
	if err != nil {
		t.Fatalf("模拟目录并发撞车 SubmitWebhookDirectory 失败: %v", err)
	}
	wantDirWinnerID := uint(dirWinnerTaskID.Load())
	if !dirInjected.Load() || wantDirWinnerID == 0 {
		t.Fatal("目录并发撞车测试注入未触发")
	}
	if dirOrphanRes.ParentTaskID != wantDirWinnerID || len(dirOrphanRes.TaskIDs) != 1 || dirOrphanRes.TaskIDs[0] != wantDirWinnerID ||
		dirOrphanRes.RequestID != "strm_dir_race_winner" || dirOrphanRes.ReusedCount != 1 {
		t.Fatalf("目录并发撞车应返回先行绑定任务与 request_id 并标记复用: got=%+v wantTaskID=%d", dirOrphanRes, wantDirWinnerID)
	}
	if notifyCount.Load() != 0 {
		t.Fatalf("目录并发撞车回退复用时不应触发 notify，got=%d", notifyCount.Load())
	}
	var dirRaceTasks []models.StrmGenerationTask
	if err := db.Db.Where("directory_path = ?", "/remote/race-orphan-dir").Find(&dirRaceTasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(dirRaceTasks) != 1 || dirRaceTasks[0].ID != wantDirWinnerID {
		t.Fatalf("目录并发撞车新建的孤儿任务未被清理: rows=%+v wantOnlyID=%d", dirRaceTasks, wantDirWinnerID)
	}

	// 2. 多协程同 Idempotency-Key + 同参并发（单文件 + 批量）：不产生孤儿任务且全部收敛到同一任务。
	notifyCount.Store(0)
	const singleWorkers = 8
	singleResults := make([]WebhookSubmitResult, singleWorkers)
	singleErrs := make([]error, singleWorkers)
	startSingleSame := make(chan struct{})
	var wgSingleSame sync.WaitGroup
	for i := range singleWorkers {
		wgSingleSame.Add(1)
		go func(idx int) {
			defer wgSingleSame.Done()
			<-startSingleSame
			singleResults[idx], singleErrs[idx] = svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID:      sp.ID,
				IdempotencyKey:  "conc-same-single-k",
				WebhookFileItem: WebhookFileItem{RemotePath: "/remote/conc-same/file.mkv"},
			})
		}(i)
	}
	close(startSingleSame)
	wgSingleSame.Wait()

	var canonicalTaskID uint
	var canonicalReqID string
	nonReused := 0
	for i := range singleWorkers {
		if singleErrs[i] != nil {
			t.Fatalf("同参并发单文件 #%d 失败: %v", i, singleErrs[i])
		}
		if i == 0 {
			canonicalTaskID = singleResults[i].TaskIDs[0]
			canonicalReqID = singleResults[i].RequestID
		} else if singleResults[i].TaskIDs[0] != canonicalTaskID || singleResults[i].RequestID != canonicalReqID {
			t.Fatalf("同参并发单文件结果不一致: [0]=%+v [%d]=%+v", singleResults[0], i, singleResults[i])
		}
		if singleResults[i].ReusedCount == 0 {
			nonReused++
		}
	}
	if nonReused != 1 || notifyCount.Load() != 1 {
		t.Fatalf("同参并发单文件应仅创建并唤醒 1 次: nonReused=%d notify=%d", nonReused, notifyCount.Load())
	}
	var sameSingleCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("path = ?", "/remote/conc-same").Count(&sameSingleCount).Error; err != nil {
		t.Fatal(err)
	}
	if sameSingleCount != 1 {
		t.Fatalf("同参并发单文件产生了孤儿任务: count=%d", sameSingleCount)
	}

	const batchWorkers = 6
	batchResults := make([]WebhookSubmitResult, batchWorkers)
	batchErrs := make([]error, batchWorkers)
	startBatchSame := make(chan struct{})
	var wgBatchSame sync.WaitGroup
	for i := range batchWorkers {
		wgBatchSame.Add(1)
		go func(idx int) {
			defer wgBatchSame.Done()
			<-startBatchSame
			batchResults[idx], batchErrs[idx] = svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				IdempotencyKey: "conc-same-batch-k",
				Items: []WebhookFileItem{
					{RemotePath: "/remote/conc-batch-same/1.mkv"},
					{RemotePath: "/remote/conc-batch-same/2.mkv"},
				},
			})
		}(i)
	}
	close(startBatchSame)
	wgBatchSame.Wait()

	var canonicalParentID uint
	var canonicalBatchReqID string
	for i := range batchWorkers {
		if batchErrs[i] != nil {
			t.Fatalf("同参并发批量 #%d 失败: %v", i, batchErrs[i])
		}
		if i == 0 {
			canonicalParentID = batchResults[i].ParentTaskID
			canonicalBatchReqID = batchResults[i].RequestID
		} else if batchResults[i].ParentTaskID != canonicalParentID || batchResults[i].RequestID != canonicalBatchReqID {
			t.Fatalf("同参并发批量结果不一致: [0]=%+v [%d]=%+v", batchResults[0], i, batchResults[i])
		}
	}
	var sameBatchChildCount int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).Where("path = ?", "/remote/conc-batch-same").Count(&sameBatchChildCount).Error; err != nil {
		t.Fatal(err)
	}
	if sameBatchChildCount != 2 {
		t.Fatalf("同参并发批量产生了孤儿子任务: count=%d", sameBatchChildCount)
	}

	// 3. 多协程同 Idempotency-Key + 异参并发（单文件 + 批量）：必有一方成功、另一方返 ErrIdempotencyKeyConflict，且无孤儿任务。
	diffSingleReqs := []WebhookFileRequest{
		{
			SyncPathID:      sp.ID,
			IdempotencyKey:  "conc-diff-single-k",
			WebhookFileItem: WebhookFileItem{RemotePath: "/remote/conc-diff-single/a.mkv"},
		},
		{
			SyncPathID:      sp.ID,
			IdempotencyKey:  "conc-diff-single-k",
			WebhookFileItem: WebhookFileItem{RemotePath: "/remote/conc-diff-single/b.mkv"},
		},
	}
	diffSingleRes := make([]WebhookSubmitResult, 2)
	diffSingleErr := make([]error, 2)
	startDiffSingle := make(chan struct{})
	var wgDiffSingle sync.WaitGroup
	for i := range 2 {
		wgDiffSingle.Add(1)
		go func(idx int) {
			defer wgDiffSingle.Done()
			<-startDiffSingle
			diffSingleRes[idx], diffSingleErr[idx] = svc.SubmitWebhookFile(ctx, diffSingleReqs[idx])
		}(i)
	}
	close(startDiffSingle)
	wgDiffSingle.Wait()

	singleOK, singleConflict := 0, 0
	var singleWinnerID uint
	for i := range 2 {
		switch {
		case diffSingleErr[i] == nil:
			singleOK++
			singleWinnerID = diffSingleRes[i].TaskIDs[0]
		case errors.Is(diffSingleErr[i], ErrIdempotencyKeyConflict):
			singleConflict++
		default:
			t.Fatalf("异参并发单文件 #%d 返回非预期错误: %v", i, diffSingleErr[i])
		}
	}
	if singleOK != 1 || singleConflict != 1 {
		t.Fatalf("异参并发单文件应 1 成功 1 冲突: ok=%d conflict=%d errs=%v", singleOK, singleConflict, diffSingleErr)
	}
	var diffSingleTasks []models.StrmGenerationTask
	if err := db.Db.Where("path = ?", "/remote/conc-diff-single").Find(&diffSingleTasks).Error; err != nil {
		t.Fatal(err)
	}
	if len(diffSingleTasks) != 1 || diffSingleTasks[0].ID != singleWinnerID {
		t.Fatalf("异参并发单文件失败方不应残留孤儿任务: rows=%+v winner=%d", diffSingleTasks, singleWinnerID)
	}

	var diffBatchParentsBefore int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("task_type = ?", models.StrmGenerationTaskTypeBatchFiles).
		Count(&diffBatchParentsBefore).Error; err != nil {
		t.Fatal(err)
	}
	diffBatchReqs := []WebhookFileBatchRequest{
		{
			SyncPathID:     sp.ID,
			IdempotencyKey: "conc-diff-batch-k",
			Items: []WebhookFileItem{
				{RemotePath: "/remote/conc-diff-batch/a1.mkv"},
				{RemotePath: "/remote/conc-diff-batch/a2.mkv"},
			},
		},
		{
			SyncPathID:     sp.ID,
			IdempotencyKey: "conc-diff-batch-k",
			Items: []WebhookFileItem{
				{RemotePath: "/remote/conc-diff-batch/b1.mkv"},
				{RemotePath: "/remote/conc-diff-batch/b2.mkv"},
			},
		},
	}
	diffBatchRes := make([]WebhookSubmitResult, 2)
	diffBatchErr := make([]error, 2)
	startDiffBatch := make(chan struct{})
	var wgDiffBatch sync.WaitGroup
	for i := range 2 {
		wgDiffBatch.Add(1)
		go func(idx int) {
			defer wgDiffBatch.Done()
			<-startDiffBatch
			diffBatchRes[idx], diffBatchErr[idx] = svc.SubmitWebhookFileBatch(ctx, diffBatchReqs[idx])
		}(i)
	}
	close(startDiffBatch)
	wgDiffBatch.Wait()

	batchOK, batchConflict := 0, 0
	var batchWinnerParentID uint
	for i := range 2 {
		switch {
		case diffBatchErr[i] == nil:
			batchOK++
			batchWinnerParentID = diffBatchRes[i].ParentTaskID
		case errors.Is(diffBatchErr[i], ErrIdempotencyKeyConflict):
			batchConflict++
		default:
			t.Fatalf("异参并发批量 #%d 返回非预期错误: %v", i, diffBatchErr[i])
		}
	}
	if batchOK != 1 || batchConflict != 1 {
		t.Fatalf("异参并发批量应 1 成功 1 冲突: ok=%d conflict=%d errs=%v", batchOK, batchConflict, diffBatchErr)
	}
	var diffBatchParentsAfter int64
	if err := db.Db.Model(&models.StrmGenerationTask{}).
		Where("task_type = ?", models.StrmGenerationTaskTypeBatchFiles).
		Count(&diffBatchParentsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if diffBatchParentsAfter != diffBatchParentsBefore+1 {
		t.Fatalf("异参并发批量失败方不应残留孤儿父任务: before=%d after=%d", diffBatchParentsBefore, diffBatchParentsAfter)
	}
	var diffBatchChildren []models.StrmGenerationTask
	if err := db.Db.Where("path = ?", "/remote/conc-diff-batch").Find(&diffBatchChildren).Error; err != nil {
		t.Fatal(err)
	}
	if len(diffBatchChildren) != 2 ||
		diffBatchChildren[0].ParentTaskId != batchWinnerParentID ||
		diffBatchChildren[1].ParentTaskId != batchWinnerParentID {
		t.Fatalf("异参并发批量失败方不应残留孤儿子任务: rows=%+v winnerParent=%d", diffBatchChildren, batchWinnerParentID)
	}
}

func TestWebhookServiceUnboundRuleValidationAndDualIDPropagation(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	ctx := context.Background()
	sp115 := paths[models.SourceType115]
	spBaidu := paths[models.SourceTypeBaiduPan]

	unboundBaiduRule := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      spBaidu.AccountId,
		Name:           "未绑定百度规则",
		SourceType:     models.SourceTypeBaiduPan,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/baidu-unbound",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	if err := db.Db.Create(unboundBaiduRule).Error; err != nil {
		t.Fatal(err)
	}
	bound115Rule := &models.DirectoryUploadRule{
		SyncPathId:     models.UintPtr(sp115.ID),
		AccountId:      sp115.AccountId,
		Name:           "绑定115规则",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: sp115.RemotePath,
		StrmEnabled:    true,
		LocalStrmPath:  sp115.LocalPath,
	}
	if err := db.Db.Create(bound115Rule).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 未绑定规则显式传错 source_type -> 400 validation error。
	if _, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unboundBaiduRule.ID),
		SourceType:            models.SourceType115,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/baidu-unbound/movie.mkv"},
	}); err == nil {
		t.Fatal("未绑定规则 source_type 不一致应返回错误")
	} else if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("未绑定规则 source_type 不一致应返回 400 validation error，got=%v", err)
	}

	// 2. 未绑定规则显式传错 account_id -> 400 validation error。
	if _, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unboundBaiduRule.ID),
		AccountID:             sp115.AccountId,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/baidu-unbound/movie.mkv"},
	}); err == nil {
		t.Fatal("未绑定规则 account_id 不一致应返回错误")
	} else if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("未绑定规则 account_id 不一致应返回 400 validation error，got=%v", err)
	}

	// 3. 省略 source_type/account_id 时自动从独立规则推断并成功受理。
	inferredRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unboundBaiduRule.ID),
		WebhookFileItem:       WebhookFileItem{RemotePath: "/baidu-unbound/movie.mkv"},
	})
	if err != nil || len(inferredRes.TaskIDs) != 1 {
		t.Fatalf("未绑定规则省略 source_type/account_id 应自动推断成功：res=%+v err=%v", inferredRes, err)
	}
	inferredTask, err := models.GetStrmGenerationTaskByID(inferredRes.TaskIDs[0])
	if err != nil || inferredTask.AccountId != spBaidu.AccountId || inferredTask.DirectoryUploadRuleId == nil || *inferredTask.DirectoryUploadRuleId != unboundBaiduRule.ID {
		t.Fatalf("未绑定规则推断落库异常：task=%+v err=%v", inferredTask, err)
	}

	// 4. 双传 sync_path_id + 不存在的 directory_upload_rule_id -> 400。
	missingRuleID := uint(999999)
	if _, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:            sp115.ID,
		DirectoryUploadRuleID: &missingRuleID,
		WebhookFileItem:       WebhookFileItem{RemotePath: "/remote/movie.mkv"},
	}); err == nil {
		t.Fatal("双传不存在的 rule_id 应返回错误")
	} else if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("双传不存在的 rule_id 应返回 400，got=%v", err)
	}

	// 5. 双传 sync_path_id + 未绑定或归属其他目录的 rule_id -> 400。
	if _, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:            sp115.ID,
		DirectoryUploadRuleID: models.UintPtr(unboundBaiduRule.ID),
		WebhookFileItem:       WebhookFileItem{RemotePath: "/remote/movie.mkv"},
	}); err == nil {
		t.Fatal("双传不归属该 sync_path 的 rule_id 应返回错误")
	} else if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("双传不归属该 sync_path 的 rule_id 应返回 400，got=%v", err)
	}

	// 6. 双传匹配的 sync_path_id + 归属 rule_id -> 202 并透传 rule_id。
	bothRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:            sp115.ID,
		DirectoryUploadRuleID: models.UintPtr(bound115Rule.ID),
		WebhookFileItem:       WebhookFileItem{RemotePath: "/remote/dual.mkv"},
	})
	if err != nil || len(bothRes.TaskIDs) != 1 {
		t.Fatalf("双传匹配 sync_path_id + rule_id 应成功：res=%+v err=%v", bothRes, err)
	}
	bothTask, err := models.GetStrmGenerationTaskByID(bothRes.TaskIDs[0])
	if err != nil || bothTask.SyncPathId != sp115.ID || bothTask.DirectoryUploadRuleId == nil || *bothTask.DirectoryUploadRuleId != bound115Rule.ID {
		t.Fatalf("双传未正确透传 directory_upload_rule_id：task=%+v err=%v", bothTask, err)
	}
}

func TestWebhookServiceRejectsUnboundFileIDOnlyDeleteWithZeroSideEffects(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	ctx := context.Background()
	sp115 := paths[models.SourceType115]

	unbound115Rule := &models.DirectoryUploadRule{
		SyncPathId:     nil,
		AccountId:      sp115.AccountId,
		Name:           "未绑定115删除校验规则",
		SourceType:     models.SourceType115,
		Enabled:        true,
		MonitorPath:    t.TempDir(),
		RemoteRootPath: "/unbound-115-del",
		StrmEnabled:    true,
		LocalStrmPath:  t.TempDir(),
	}
	if err := db.Db.Create(unbound115Rule).Error; err != nil {
		t.Fatal(err)
	}

	var tasksBefore, reqsBefore int64
	db.Db.Model(&models.StrmGenerationTask{}).Count(&tasksBefore)
	db.Db.Model(&models.StrmWebhookRequest{}).Count(&reqsBefore)

	// 仅传 115 file_id 删除未绑定规则 -> 立即返 400 且不创建任务或幂等记录。
	if _, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unbound115Rule.ID),
		IdempotencyKey:        "unbound-del-fileid-only",
		WebhookFileItem:       WebhookFileItem{Action: WebhookFileActionDelete, FileID: "115-only-id"},
	}); err == nil {
		t.Fatal("独立规则仅传 file_id 删除应立即返回 400")
	} else if _, ok := errors.AsType[validation.Error](err); !ok {
		t.Fatalf("独立规则仅传 file_id 删除应立即返回 400 validation error，got=%v", err)
	}

	var tasksAfter, reqsAfter int64
	db.Db.Model(&models.StrmGenerationTask{}).Count(&tasksAfter)
	db.Db.Model(&models.StrmWebhookRequest{}).Count(&reqsAfter)
	if tasksAfter != tasksBefore || reqsAfter != reqsBefore {
		t.Fatalf("被拒请求不应创建任务或幂等记录：tasks=%d->%d reqs=%d->%d", tasksBefore, tasksAfter, reqsBefore, reqsAfter)
	}

	// 同规则提供 remote_path 删除应正常受理。
	okRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		DirectoryUploadRuleID: models.UintPtr(unbound115Rule.ID),
		WebhookFileItem:       WebhookFileItem{Action: WebhookFileActionDelete, FileID: "115-only-id", RemotePath: "/unbound-115-del/ep01.mkv"},
	})
	if err != nil || len(okRes.TaskIDs) != 1 {
		t.Fatalf("独立规则提供 remote_path 删除应正常受理：res=%+v err=%v", okRes, err)
	}
}

func TestWebhookServiceAutoMatchesLocalPathWhenSourceTypeOmitted(t *testing.T) {
	_, svc := setupWebhookServiceTestDB(t)
	ctx := context.Background()

	localRoot := filepath.Join(t.TempDir(), "LocalMedia")
	if runtime.GOOS == "windows" {
		localRoot = `D:\WebhookLocalMedia`
	}
	spLocal := &models.SyncPath{
		SourceType: models.SourceTypeLocal,
		RemotePath: localRoot,
		LocalPath:  t.TempDir(),
	}
	if err := db.Db.Create(spLocal).Error; err != nil {
		t.Fatal(err)
	}

	sampleFile := filepath.Join(localRoot, "Movies", "film.mkv")
	// 省略 source_type 与 sync_path_id，单文件自动匹配必须命中 local 同步目录。
	fileRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		WebhookFileItem: WebhookFileItem{RemotePath: sampleFile},
	})
	if err != nil || len(fileRes.TaskIDs) != 1 {
		t.Fatalf("省略 source_type 自动匹配 local 单文件失败：res=%+v err=%v", fileRes, err)
	}
	task, err := models.GetStrmGenerationTaskByID(fileRes.TaskIDs[0])
	if err != nil || task.SyncPathId != spLocal.ID {
		t.Fatalf("单文件未匹配到 local 同步目录：task=%+v wantSyncPath=%d err=%v", task, spLocal.ID, err)
	}

	// 批量提交省略 source_type 与 sync_path_id 同样必须命中 local 同步目录。
	batchRes, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		Items: []WebhookFileItem{
			{RemotePath: filepath.Join(localRoot, "Movies", "ep01.mkv")},
			{RemotePath: filepath.Join(localRoot, "Movies", "ep02.mkv")},
		},
	})
	if err != nil || batchRes.AcceptedCount != 2 {
		t.Fatalf("省略 source_type 自动匹配 local 批量失败：res=%+v err=%v", batchRes, err)
	}
	parentTask, err := models.GetStrmGenerationTaskByID(batchRes.ParentTaskID)
	if err != nil || parentTask.SyncPathId != spLocal.ID {
		t.Fatalf("批量未匹配到 local 同步目录：task=%+v wantSyncPath=%d err=%v", parentTask, spLocal.ID, err)
	}
}

func TestComputeStrmRefreshStatusRequiresActualSubmission(t *testing.T) {
	// 1. 已完成但 RefreshSubmitted=false 的独立任务绝不误报 "submitted"。
	standaloneNotSubmitted := &models.StrmGenerationTask{
		Status:           models.StrmGenerationStatusCompleted,
		RefreshEmby:      true,
		RefreshSubmitted: false,
		ChangedItems:     1,
	}
	if got := computeStrmRefreshStatus(standaloneNotSubmitted); got == "submitted" || got != "skipped" {
		t.Fatalf("独立任务 RefreshSubmitted=false 误报 refresh_status=%q，期望 skipped", got)
	}

	// 2. 已完成但 RefreshSubmitted=false 的批量子任务（等父任务汇总）应报 "pending" 而非 "submitted"。
	childNotSubmitted := &models.StrmGenerationTask{
		ParentTaskId:     42,
		Status:           models.StrmGenerationStatusCompleted,
		RefreshEmby:      true,
		RefreshSubmitted: false,
		ChangedItems:     1,
	}
	if got := computeStrmRefreshStatus(childNotSubmitted); got != "pending" {
		t.Fatalf("未汇总批量子任务 refresh_status=%q，期望 pending", got)
	}

	// 3. RefreshSubmitted=true 时准确报 "submitted"。
	submitted := &models.StrmGenerationTask{
		Status:           models.StrmGenerationStatusCompleted,
		RefreshEmby:      true,
		RefreshSubmitted: true,
		ChangedItems:     1,
	}
	if got := computeStrmRefreshStatus(submitted); got != "submitted" {
		t.Fatalf("RefreshSubmitted=true refresh_status=%q，期望 submitted", got)
	}

	// 4. 虚拟批次聚合在关联任务均未实际提交刷新时绝不误报 "submitted"。
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]
	ctx := context.Background()
	t1, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeFile,
		SyncPathId:  sp.ID,
		AccountId:   sp.AccountId,
		RefreshEmby: true,
		FileId:      "rs-1",
		Path:        "/remote",
		FileName:    "rs1.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(t1).Updates(map[string]any{
		"status":            models.StrmGenerationStatusCompleted,
		"changed_items":     1,
		"refresh_submitted": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	rec := &models.StrmWebhookRequest{
		RequestId:   "strm_virtual_no_submit",
		Scope:       "batch",
		SyncPathId:  sp.ID,
		AccountId:   sp.AccountId,
		RefreshEmby: true,
	}
	rec.SetTaskIDs([]uint{t1.ID})
	if err := db.Db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}
	detail, err := svc.GetStrmTaskDetail(ctx, 0, StrmTaskDetailOptions{RequestID: rec.RequestId})
	if err != nil {
		t.Fatal(err)
	}
	if detail.RefreshStatus == "submitted" || detail.RefreshStatus != "skipped" {
		t.Fatalf("虚拟批次未提交刷新时误报 refresh_status=%q，期望 skipped", detail.RefreshStatus)
	}

	// 5. 父子任务详情：父任务在 waiting_children 时已完成子项报 pending；父任务刷新提交后子项同步报 submitted。
	parent, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:      models.StrmGenerationSourceWebhook,
		TaskType:    models.StrmGenerationTaskTypeBatchFiles,
		SyncPathId:  sp.ID,
		AccountId:   sp.AccountId,
		RefreshEmby: true,
		TotalItems:  2,
		Status:      models.StrmGenerationStatusWaitingChildren,
	})
	if err != nil {
		t.Fatal(err)
	}
	childDone, err := models.EnqueueStrmGenerationTask(&models.StrmGenerationTask{
		Source:       models.StrmGenerationSourceWebhook,
		TaskType:     models.StrmGenerationTaskTypeFile,
		ParentTaskId: parent.ID,
		SyncPathId:   sp.ID,
		AccountId:    sp.AccountId,
		RefreshEmby:  true,
		FileId:       "rs-child-1",
		Path:         "/remote",
		FileName:     "c1.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Model(childDone).Updates(map[string]any{
		"status":            models.StrmGenerationStatusCompleted,
		"changed_items":     1,
		"refresh_submitted": false,
	}).Error; err != nil {
		t.Fatal(err)
	}
	parentWaitingDetail, err := svc.GetStrmTaskDetail(ctx, parent.ID, StrmTaskDetailOptions{IncludeChildren: true})
	if err != nil || len(parentWaitingDetail.Children) != 1 || parentWaitingDetail.Children[0].RefreshStatus != "pending" {
		t.Fatalf("父任务等待子项期间，已完成子项应报 pending：detail=%+v err=%v", parentWaitingDetail, err)
	}
	if err := db.Db.Model(parent).Updates(map[string]any{
		"status":            models.StrmGenerationStatusCompleted,
		"changed_items":     1,
		"refresh_submitted": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	parentSubmittedDetail, err := svc.GetStrmTaskDetail(ctx, parent.ID, StrmTaskDetailOptions{IncludeChildren: true})
	if err != nil || len(parentSubmittedDetail.Children) != 1 || parentSubmittedDetail.Children[0].RefreshStatus != "submitted" {
		t.Fatalf("父任务刷新已提交后，已完成子项应同步报 submitted：detail=%+v err=%v", parentSubmittedDetail, err)
	}
}

func TestWebhookBatchAndStandaloneCrossModeDedupConflict(t *testing.T) {
	ctx := context.Background()

	actions := []struct {
		name     string
		action   string
		taskType models.StrmGenerationTaskType
	}{
		{name: "upsert", action: WebhookFileActionUpsert, taskType: models.StrmGenerationTaskTypeFile},
		{name: "delete", action: WebhookFileActionDelete, taskType: models.StrmGenerationTaskTypeFileDelete},
	}

	for _, act := range actions {
		t.Run("115_standalone_to_batch_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceType115]

			oldStandalone, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "fid_115_old",
					PickCode: "pc_115_old",
					Path:     "/remote/cross-s2b",
					FileName: "Movie.mkv",
				},
			})
			if err != nil || len(oldStandalone.TaskIDs) != 1 {
				t.Fatalf("submit old standalone 115 %s failed: res=%+v err=%v", act.name, oldStandalone, err)
			}
			oldID := oldStandalone.TaskIDs[0]

			// Replacement with differing file_id & pick_code MUST NOT reuse old standalone task.
			batchReplace, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_new",
						PickCode: "pc_115_new",
						Path:     "/remote/cross-s2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit replacement batch 115 %s failed: %v", act.name, err)
			}
			if batchReplace.ReusedCount != 0 || batchReplace.Results[0].Reused || batchReplace.Results[0].TaskID == oldID || batchReplace.ParentTaskID == 0 {
				t.Fatalf("replacement batch 115 %s should create new child instead of reusing oldID=%d: res=%+v", act.name, oldID, batchReplace)
			}
			newChild, err := models.GetStrmGenerationTaskByID(batchReplace.Results[0].TaskID)
			if err != nil || newChild.FileId != "fid_115_new" || newChild.PickCode != "pc_115_new" || newChild.TaskType != act.taskType {
				t.Fatalf("unexpected new child 115 %s: task=%+v err=%v", act.name, newChild, err)
			}

			// Same file_id but conflicting pick_code MUST ALSO NOT reuse old standalone task.
			batchPickConflict, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_old",
						PickCode: "pc_115_conflict",
						Path:     "/remote/cross-s2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit pick_code-conflict batch 115 %s failed: %v", act.name, err)
			}
			if batchPickConflict.ReusedCount != 0 || batchPickConflict.Results[0].Reused || batchPickConflict.Results[0].TaskID == oldID {
				t.Fatalf("pick_code-conflict batch 115 %s must not reuse oldID=%d: res=%+v", act.name, oldID, batchPickConflict)
			}

			// Genuinely identical item MUST still reuse old standalone task.
			batchSame, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_old",
						PickCode: "pc_115_old",
						Path:     "/remote/cross-s2b",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "fid_115_extra",
						PickCode: "pc_115_extra",
						Path:     "/remote/cross-s2b",
						FileName: "Extra.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit identical batch 115 %s failed: %v", act.name, err)
			}
			if !batchSame.Results[0].Reused || batchSame.Results[0].TaskID != oldID {
				t.Fatalf("identical batch item 115 %s should reuse oldID=%d: res=%+v", act.name, oldID, batchSame.Results)
			}
		})

		t.Run("115_batch_to_standalone_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceType115]

			oldBatch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_old",
						PickCode: "pc_115_old",
						Path:     "/remote/cross-b2s",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || len(oldBatch.Results) != 1 {
				t.Fatalf("submit old batch 115 %s failed: res=%+v err=%v", act.name, oldBatch, err)
			}
			oldChildID := oldBatch.Results[0].TaskID

			// Standalone replacement with differing file_id & pick_code MUST NOT reuse old batch child.
			singleReplace, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "fid_115_new",
					PickCode: "pc_115_new",
					Path:     "/remote/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit replacement standalone 115 %s failed: %v", act.name, err)
			}
			if singleReplace.ReusedCount != 0 || singleReplace.TaskIDs[0] == oldChildID {
				t.Fatalf("replacement standalone 115 %s must not reuse oldChildID=%d: res=%+v", act.name, oldChildID, singleReplace)
			}
			stored, err := models.GetStrmGenerationTaskByID(singleReplace.TaskIDs[0])
			if err != nil || stored.ParentTaskId != 0 || stored.FileId != "fid_115_new" || stored.PickCode != "pc_115_new" || stored.TaskType != act.taskType {
				t.Fatalf("unexpected standalone replacement 115 %s: task=%+v err=%v", act.name, stored, err)
			}

			// Standalone with same file_id but differing pick_code MUST NOT reuse old batch child.
			singlePickConflict, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "fid_115_old",
					PickCode: "pc_115_conflict",
					Path:     "/remote/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit pick_code-conflict standalone 115 %s failed: %v", act.name, err)
			}
			if singlePickConflict.ReusedCount != 0 || singlePickConflict.TaskIDs[0] == oldChildID {
				t.Fatalf("pick_code-conflict standalone 115 %s must not reuse oldChildID=%d: res=%+v", act.name, oldChildID, singlePickConflict)
			}

			// Genuinely identical standalone MUST still reuse old batch child.
			singleSame, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "fid_115_old",
					PickCode: "pc_115_old",
					Path:     "/remote/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit identical standalone 115 %s failed: %v", act.name, err)
			}
			if singleSame.ReusedCount != 1 || singleSame.TaskIDs[0] != oldChildID {
				t.Fatalf("identical standalone 115 %s should reuse oldChildID=%d: res=%+v", act.name, oldChildID, singleSame)
			}
		})

		t.Run("baidupan_standalone_to_batch_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceTypeBaiduPan]

			// Create two active standalone tasks at the same path with identical path FileId but distinct fs_id PickCodes.
			standalone1, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/cross-s2b/Movie.mkv",
					PickCode: "900100",
					Path:     "/baidu_media/cross-s2b",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone1 BaiduPan %s failed: %v", act.name, err)
			}
			standalone2, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/cross-s2b/Movie.mkv",
					PickCode: "900200",
					Path:     "/baidu_media/cross-s2b",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone2 BaiduPan %s failed: %v", act.name, err)
			}
			id1, id2 := standalone1.TaskIDs[0], standalone2.TaskIDs[0]
			if id1 == id2 {
				t.Fatalf("distinct BaiduPan fs_id standalone tasks should not collapse: id=%d", id1)
			}

			// 1. Replacement with same path FileID and new PickCode 900300 MUST NOT reuse id1 or id2.
			batchNewPick, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/cross-s2b/Movie.mkv",
						PickCode: "900300",
						Path:     "/baidu_media/cross-s2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit batch new pick_code BaiduPan %s failed: %v", act.name, err)
			}
			if batchNewPick.ReusedCount != 0 || batchNewPick.Results[0].Reused || batchNewPick.Results[0].TaskID == id1 || batchNewPick.Results[0].TaskID == id2 {
				t.Fatalf("new pick_code batch BaiduPan %s must not reuse id1=%d or id2=%d: res=%+v", act.name, id1, id2, batchNewPick)
			}

			// 2. Replacement passing new fs_id 900400 in FileID (empty PickCode) MUST NOT reuse id1 or id2 (cross-representation conflict).
			batchNewFsID, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "900400",
						PickCode: "",
						Path:     "/baidu_media/cross-s2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit batch new fs_id BaiduPan %s failed: %v", act.name, err)
			}
			if batchNewFsID.ReusedCount != 0 || batchNewFsID.Results[0].Reused || batchNewFsID.Results[0].TaskID == id1 || batchNewFsID.Results[0].TaskID == id2 {
				t.Fatalf("new fs_id-in-file_id batch BaiduPan %s must not reuse id1=%d or id2=%d: res=%+v", act.name, id1, id2, batchNewFsID)
			}

			// 3. Batch item matching standalone2 (PickCode 900200) must skip conflicting standalone1 in byFileID slice and reuse id2.
			batchMatch2, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/cross-s2b/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/cross-s2b",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/cross-s2b/Anchor.mkv",
						PickCode: "900999",
						Path:     "/baidu_media/cross-s2b",
						FileName: "Anchor.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit matching standalone2 batch BaiduPan %s failed: %v", act.name, err)
			}
			if !batchMatch2.Results[0].Reused || batchMatch2.Results[0].TaskID != id2 {
				t.Fatalf("matching batch item BaiduPan %s should reuse id2=%d: res=%+v", act.name, id2, batchMatch2.Results)
			}

			// 4. Batch item carrying standalone1's fs_id 900100 in FileID (empty PickCode) should reuse id1 via byPathName.
			batchMatch1Cross, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "900100",
						PickCode: "",
						Path:     "/baidu_media/cross-s2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit cross-repr matching batch BaiduPan %s failed: %v", act.name, err)
			}
			if !batchMatch1Cross.Results[0].Reused || batchMatch1Cross.Results[0].TaskID != id1 {
				t.Fatalf("cross-repr matching batch item BaiduPan %s should reuse id1=%d: res=%+v", act.name, id1, batchMatch1Cross.Results)
			}
		})

		t.Run("baidupan_batch_to_standalone_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceTypeBaiduPan]

			// Active batch containing two distinct BaiduPan versions at the same (path, file_name):
			// child1 uses path FileID + PickCode=910100, child2 uses fs_id FileID=910200 + empty PickCode.
			batch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/cross-b2s/Movie.mkv",
						PickCode: "910100",
						Path:     "/baidu_media/cross-b2s",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "910200",
						PickCode: "",
						Path:     "/baidu_media/cross-b2s",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || len(batch.Results) != 2 {
				t.Fatalf("submit active batch BaiduPan %s failed: res=%+v err=%v", act.name, batch, err)
			}
			child1ID, child2ID := batch.Results[0].TaskID, batch.Results[1].TaskID
			if child1ID == child2ID {
				t.Fatalf("two distinct BaiduPan batch items should produce separate children: id=%d", child1ID)
			}

			// 1. Standalone replacement with PickCode 910300 MUST NOT reuse child1 or child2.
			singleNewPick, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/cross-b2s/Movie.mkv",
					PickCode: "910300",
					Path:     "/baidu_media/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone new pick_code BaiduPan %s failed: %v", act.name, err)
			}
			if singleNewPick.ReusedCount != 0 || singleNewPick.TaskIDs[0] == child1ID || singleNewPick.TaskIDs[0] == child2ID {
				t.Fatalf("new pick_code standalone BaiduPan %s must not reuse child1=%d or child2=%d: res=%+v", act.name, child1ID, child2ID, singleNewPick)
			}

			// 2. Standalone replacement with fs_id 910400 in FileID MUST NOT reuse child1 or child2.
			singleNewFsID, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "910400",
					PickCode: "",
					Path:     "/baidu_media/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone new fs_id BaiduPan %s failed: %v", act.name, err)
			}
			if singleNewFsID.ReusedCount != 0 || singleNewFsID.TaskIDs[0] == child1ID || singleNewFsID.TaskIDs[0] == child2ID {
				t.Fatalf("new fs_id standalone BaiduPan %s must not reuse child1=%d or child2=%d: res=%+v", act.name, child1ID, child2ID, singleNewFsID)
			}

			// 3. Standalone matching child1 (PickCode 910100) MUST reuse child1.
			singleMatch1, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/cross-b2s/Movie.mkv",
					PickCode: "910100",
					Path:     "/baidu_media/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone matching child1 BaiduPan %s failed: %v", act.name, err)
			}
			if singleMatch1.ReusedCount != 1 || singleMatch1.TaskIDs[0] != child1ID {
				t.Fatalf("matching standalone BaiduPan %s should reuse child1=%d: res=%+v", act.name, child1ID, singleMatch1)
			}

			// 4. Standalone with path FileID + PickCode 910200 must skip conflicting child1 (Find+skip) and reuse child2.
			singleMatch2Cross, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/cross-b2s/Movie.mkv",
					PickCode: "910200",
					Path:     "/baidu_media/cross-b2s",
					FileName: "Movie.mkv",
				},
			})
			if err != nil {
				t.Fatalf("submit standalone matching child2 cross-repr BaiduPan %s failed: %v", act.name, err)
			}
			if singleMatch2Cross.ReusedCount != 1 || singleMatch2Cross.TaskIDs[0] != child2ID {
				t.Fatalf("cross-repr matching standalone BaiduPan %s should skip child1=%d and reuse child2=%d: res=%+v", act.name, child1ID, child2ID, singleMatch2Cross)
			}
		})
	}

	t.Run("source_aware_conflict_helper", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			sourceType models.SourceType
			row        models.StrmGenerationTask
			item       WebhookFileItem
			want       bool
		}{
			{
				name:       "openlist_same_normalized_path",
				sourceType: models.SourceTypeOpenList,
				row:        models.StrmGenerationTask{FileId: "/openlist_media/Movie.mkv", FileName: "Movie.mkv"},
				item:       WebhookFileItem{FileID: "openlist_media//Movie.mkv", FileName: "Movie.mkv"},
				want:       false,
			},
			{
				name:       "openlist_different_path",
				sourceType: models.SourceTypeOpenList,
				row:        models.StrmGenerationTask{FileId: "/openlist_media/Old.mkv", FileName: "Movie.mkv"},
				item:       WebhookFileItem{FileID: "/openlist_media/New.mkv", FileName: "Movie.mkv"},
				want:       true,
			},
			{
				name:       "openlist_different_pick_code",
				sourceType: models.SourceTypeOpenList,
				row:        models.StrmGenerationTask{FileId: "/openlist_media/Movie.mkv", PickCode: "sign-1", FileName: "Movie.mkv"},
				item:       WebhookFileItem{FileID: "/openlist_media/Movie.mkv", PickCode: "sign-2", FileName: "Movie.mkv"},
				want:       true,
			},
			{
				name:       "local_same_normalized_path",
				sourceType: models.SourceTypeLocal,
				row:        models.StrmGenerationTask{FileId: "/local/dir/Movie.mkv", FileName: "Movie.mkv"},
				item:       WebhookFileItem{FileID: "/local/dir//Movie.mkv", FileName: "Movie.mkv"},
				want:       false,
			},
			{
				name:       "local_different_path",
				sourceType: models.SourceTypeLocal,
				row:        models.StrmGenerationTask{FileId: "/local/dir/Old.mkv", FileName: "Movie.mkv"},
				item:       WebhookFileItem{FileID: "/local/dir/New.mkv", FileName: "Movie.mkv"},
				want:       true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := webhookTaskConflictsWithItem(tc.sourceType, tc.row, tc.item); got != tc.want {
					t.Fatalf("webhookTaskConflictsWithItem(%s) = %v, want %v", tc.sourceType, got, tc.want)
				}
			})
		}
	})
}

func TestWebhookBatchCanonicalKeyIncludesPickCode(t *testing.T) {
	ctx := context.Background()

	t.Run("canonical_key_helper_includes_pick_code", func(t *testing.T) {
		k1 := canonicalWebhookItemKey(models.SourceTypeBaiduPan, WebhookFileActionUpsert, WebhookFileItem{
			FileID:   "/baidu_media/Movie.mkv",
			PickCode: "900100",
			Path:     "/baidu_media",
			FileName: "Movie.mkv",
		})
		k2 := canonicalWebhookItemKey(models.SourceTypeBaiduPan, WebhookFileActionUpsert, WebhookFileItem{
			FileID:   "/baidu_media/Movie.mkv",
			PickCode: "900200",
			Path:     "/baidu_media",
			FileName: "Movie.mkv",
		})
		if k1 == k2 {
			t.Fatalf("differing pick_code must produce distinct canonical keys: %q", k1)
		}
		fromTask := canonicalKeyFromTask(models.SourceTypeBaiduPan, &models.StrmGenerationTask{
			TaskType: models.StrmGenerationTaskTypeFile,
			FileId:   "/baidu_media/Movie.mkv",
			PickCode: "900100",
			Path:     "/baidu_media",
			FileName: "Movie.mkv",
		})
		if fromTask != k1 {
			t.Fatalf("canonicalKeyFromTask mismatch: got=%q want=%q", fromTask, k1)
		}
	})

	actions := []struct {
		name     string
		action   string
		taskType models.StrmGenerationTaskType
	}{
		{name: "upsert", action: WebhookFileActionUpsert, taskType: models.StrmGenerationTaskTypeFile},
		{name: "delete", action: WebhookFileActionDelete, taskType: models.StrmGenerationTaskTypeFileDelete},
	}

	for _, act := range actions {
		t.Run("batch_to_batch_replacement_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			spBaidu := paths[models.SourceTypeBaiduPan]
			sp115 := paths[models.SourceType115]

			// BaiduPan: same (action, file_id, path, file_name) with differing pick_code creates a new batch & child.
			b1, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: spBaidu.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/b2b/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/b2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || b1.ParentTaskID == 0 || len(b1.Results) != 1 {
				t.Fatalf("submit baidu batch 1 (%s) failed: res=%+v err=%v", act.name, b1, err)
			}

			b2, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: spBaidu.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/b2b/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/b2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit baidu replacement batch 2 (%s) failed: %v", act.name, err)
			}
			if b2.ParentTaskID == 0 || b2.ParentTaskID == b1.ParentTaskID || b2.ReusedCount != 0 || b2.Results[0].Reused || b2.Results[0].TaskID == b1.Results[0].TaskID {
				t.Fatalf("baidu replacement batch 2 (%s) must create new task instead of replaying batch 1: b1=%+v b2=%+v", act.name, b1, b2)
			}
			child2, err := models.GetStrmGenerationTaskByID(b2.Results[0].TaskID)
			if err != nil || child2.PickCode != "900200" || child2.TaskType != act.taskType {
				t.Fatalf("unexpected baidu batch 2 child (%s): task=%+v err=%v", act.name, child2, err)
			}

			// Clear snapshot JSON on b1 parent to verify legacy replay fallback via canonicalKeyFromTask still matches 900100.
			if err := db.Db.Model(&models.StrmGenerationTask{}).
				Where("id = ?", b1.ParentTaskID).
				Update("remote_paths_json", "").Error; err != nil {
				t.Fatal(err)
			}
			b1Replay, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: spBaidu.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/b2b/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/b2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || b1Replay.ParentTaskID != b1.ParentTaskID || b1Replay.ReusedCount != 1 || b1Replay.Results[0].TaskID != b1.Results[0].TaskID {
				t.Fatalf("baidu batch 1 legacy replay (%s) should reuse b1: b1=%+v replay=%+v err=%v", act.name, b1, b1Replay, err)
			}

			// 115: same file_id & path with updated pick_code must also create a distinct batch & child.
			b115Old, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp115.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_b2b",
						PickCode: "pc_115_v1",
						Path:     "/remote/b2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || b115Old.ParentTaskID == 0 {
				t.Fatalf("submit 115 batch 1 (%s) failed: res=%+v err=%v", act.name, b115Old, err)
			}
			b115New, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp115.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "fid_115_b2b",
						PickCode: "pc_115_v2",
						Path:     "/remote/b2b",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit 115 replacement batch 2 (%s) failed: %v", act.name, err)
			}
			if b115New.ParentTaskID == b115Old.ParentTaskID || b115New.ReusedCount != 0 || b115New.Results[0].TaskID == b115Old.Results[0].TaskID {
				t.Fatalf("115 replacement batch (%s) must create new task: old=%+v new=%+v", act.name, b115Old, b115New)
			}
			child115New, err := models.GetStrmGenerationTaskByID(b115New.Results[0].TaskID)
			if err != nil || child115New.PickCode != "pc_115_v2" || child115New.TaskType != act.taskType {
				t.Fatalf("unexpected 115 batch 2 child (%s): task=%+v err=%v", act.name, child115New, err)
			}
		})

		t.Run("intra_batch_same_path_differing_pick_code_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceTypeBaiduPan]

			// 1. Fresh intra-batch: two distinct pick_codes preserved, while exact duplicate of item[0] is still deduped.
			batch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/intra/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/intra",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("intra-batch submit (%s) failed: %v", act.name, err)
			}
			if batch.ParentTaskID == 0 || batch.AcceptedCount != 3 || batch.ReusedCount != 1 {
				t.Fatalf("intra-batch counts unexpected (%s): %+v", act.name, batch)
			}
			if batch.Results[0].Reused || batch.Results[1].Reused || !batch.Results[2].Reused {
				t.Fatalf("intra-batch reused flags unexpected (%s): %+v", act.name, batch.Results)
			}
			if batch.Results[0].TaskID == batch.Results[1].TaskID || batch.Results[2].TaskID != batch.Results[0].TaskID {
				t.Fatalf("intra-batch task IDs unexpected (%s): %+v", act.name, batch.Results)
			}
			parent, err := models.GetStrmGenerationTaskByID(batch.ParentTaskID)
			if err != nil || parent.TotalItems != 2 {
				t.Fatalf("intra-batch parent TotalItems should be 2 (%s): parent=%+v err=%v", act.name, parent, err)
			}
			c0, err := models.GetStrmGenerationTaskByID(batch.Results[0].TaskID)
			if err != nil || c0.PickCode != "900100" {
				t.Fatalf("intra-batch child 0 pick_code unexpected (%s): task=%+v err=%v", act.name, c0, err)
			}
			c1, err := models.GetStrmGenerationTaskByID(batch.Results[1].TaskID)
			if err != nil || c1.PickCode != "900200" {
				t.Fatalf("intra-batch child 1 pick_code unexpected (%s): task=%+v err=%v", act.name, c1, err)
			}

			// Reversed replay maps each item back to its own child ID.
			reordered, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/intra/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/intra",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || reordered.ParentTaskID != batch.ParentTaskID || reordered.ReusedCount != 2 {
				t.Fatalf("intra-batch reversed replay (%s) failed: batch=%+v reordered=%+v err=%v", act.name, batch, reordered, err)
			}
			if reordered.Results[0].TaskID != c1.ID || reordered.Results[1].TaskID != c0.ID {
				t.Fatalf("intra-batch reversed replay mapping corrupted (%s): want=[%d,%d] got=%+v", act.name, c1.ID, c0.ID, reordered.Results)
			}

			// 2. Active standalone S1 matches item[0] (900100) and conflicts with item[1] (900200):
			//    snapshotTaskIDByKey must preserve both S1.ID and new child C1.ID without overwriting.
			standalone, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID: sp.ID,
				WebhookFileItem: WebhookFileItem{
					Action:   act.action,
					FileID:   "/baidu_media/intra-snap/Movie.mkv",
					PickCode: "900100",
					Path:     "/baidu_media/intra-snap",
					FileName: "Movie.mkv",
				},
			})
			if err != nil || len(standalone.TaskIDs) != 1 {
				t.Fatalf("submit standalone S1 (%s) failed: res=%+v err=%v", act.name, standalone, err)
			}
			s1ID := standalone.TaskIDs[0]

			mixedBatch, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				Action:         act.action,
				IdempotencyKey: "intra-snap-k-" + act.name,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil {
				t.Fatalf("submit mixed intra-batch (%s) failed: %v", act.name, err)
			}
			if mixedBatch.ParentTaskID == 0 || mixedBatch.AcceptedCount != 2 || mixedBatch.ReusedCount != 1 {
				t.Fatalf("mixed intra-batch counts unexpected (%s): %+v", act.name, mixedBatch)
			}
			if !mixedBatch.Results[0].Reused || mixedBatch.Results[0].TaskID != s1ID {
				t.Fatalf("item[0] (%s) should reuse S1=%d: got=%+v", act.name, s1ID, mixedBatch.Results[0])
			}
			c1NewID := mixedBatch.Results[1].TaskID
			if mixedBatch.Results[1].Reused || c1NewID == 0 || c1NewID == s1ID {
				t.Fatalf("item[1] (%s) should create new child distinct from S1=%d: got=%+v", act.name, s1ID, mixedBatch.Results[1])
			}
			mixedParent, err := models.GetStrmGenerationTaskByID(mixedBatch.ParentTaskID)
			if err != nil || mixedParent.TotalItems != 1 {
				t.Fatalf("mixed parent TotalItems should be 1 (%s): parent=%+v err=%v", act.name, mixedParent, err)
			}
			c1New, err := models.GetStrmGenerationTaskByID(c1NewID)
			if err != nil || c1New.PickCode != "900200" {
				t.Fatalf("mixed child pick_code unexpected (%s): task=%+v err=%v", act.name, c1New, err)
			}

			// Complete standalone S1 so replay strictly exercises snapshotTaskIDByKey.
			if err := db.Db.Model(&models.StrmGenerationTask{}).
				Where("id = ?", s1ID).
				Update("status", models.StrmGenerationStatusCompleted).Error; err != nil {
				t.Fatal(err)
			}

			// Replay in reversed order both via Idempotency-Key receipt and via parent content-hash snapshot.
			idemReplay, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				Action:         act.action,
				IdempotencyKey: "intra-snap-k-" + act.name,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || idemReplay.ParentTaskID != mixedBatch.ParentTaskID || idemReplay.ReusedCount != 2 {
				t.Fatalf("mixed idem replay (%s) failed: mixed=%+v replay=%+v err=%v", act.name, mixedBatch, idemReplay, err)
			}
			if idemReplay.Results[0].TaskID != c1NewID || idemReplay.Results[1].TaskID != s1ID {
				t.Fatalf("mixed idem snapshot corrupted (%s): want=[%d,%d] got=%+v", act.name, c1NewID, s1ID, idemReplay.Results)
			}

			parentReplay, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp.ID,
				Action:     act.action,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
					{
						FileID:   "/baidu_media/intra-snap/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/intra-snap",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || parentReplay.ParentTaskID != mixedBatch.ParentTaskID || parentReplay.ReusedCount != 2 {
				t.Fatalf("mixed parent snapshot replay (%s) failed: mixed=%+v replay=%+v err=%v", act.name, mixedBatch, parentReplay, err)
			}
			if parentReplay.Results[0].TaskID != c1NewID || parentReplay.Results[1].TaskID != s1ID {
				t.Fatalf("mixed parent snapshot corrupted (%s): want=[%d,%d] got=%+v", act.name, c1NewID, s1ID, parentReplay.Results)
			}
		})

		t.Run("same_idempotency_key_differing_pick_code_conflicts_"+act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp := paths[models.SourceTypeBaiduPan]
			idemKey := "batch-pick-idem-conflict-" + act.name

			b1, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				Action:         act.action,
				IdempotencyKey: idemKey,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/idem-pick/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/idem-pick",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || b1.ParentTaskID == 0 {
				t.Fatalf("submit initial batch (%s) failed: res=%+v err=%v", act.name, b1, err)
			}

			var countBefore int64
			if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countBefore).Error; err != nil {
				t.Fatal(err)
			}

			_, err = svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				Action:         act.action,
				IdempotencyKey: idemKey,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/idem-pick/Movie.mkv",
						PickCode: "900200",
						Path:     "/baidu_media/idem-pick",
						FileName: "Movie.mkv",
					},
				},
			})
			if !errors.Is(err, ErrIdempotencyKeyConflict) {
				t.Fatalf("same Idempotency-Key with differing pick_code (%s) must return ErrIdempotencyKeyConflict, got=%v", act.name, err)
			}

			var countAfter int64
			if err := db.Db.Model(&models.StrmGenerationTask{}).Count(&countAfter).Error; err != nil {
				t.Fatal(err)
			}
			if countAfter != countBefore {
				t.Fatalf("conflicting batch (%s) must not create orphan tasks: before=%d after=%d", act.name, countBefore, countAfter)
			}

			// Original pick_code still replays cleanly with the same Idempotency-Key.
			b1Replay, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID:     sp.ID,
				Action:         act.action,
				IdempotencyKey: idemKey,
				Items: []WebhookFileItem{
					{
						FileID:   "/baidu_media/idem-pick/Movie.mkv",
						PickCode: "900100",
						Path:     "/baidu_media/idem-pick",
						FileName: "Movie.mkv",
					},
				},
			})
			if err != nil || b1Replay.ParentTaskID != b1.ParentTaskID || b1Replay.RequestID != b1.RequestID || b1Replay.Results[0].TaskID != b1.Results[0].TaskID {
				t.Fatalf("original pick_code replay (%s) should still succeed: b1=%+v replay=%+v err=%v", act.name, b1, b1Replay, err)
			}
		})
	}
}

func TestWebhookSingleFileBoundRuleDoesNotReuseRulelessBatchChild(t *testing.T) {
	ctx := context.Background()

	actions := []struct {
		name     string
		action   string
		taskType models.StrmGenerationTaskType
	}{
		{name: "upsert", action: WebhookFileActionUpsert, taskType: models.StrmGenerationTaskTypeFile},
		{name: "delete", action: WebhookFileActionDelete, taskType: models.StrmGenerationTaskTypeFileDelete},
	}

	for _, act := range actions {
		t.Run(act.name, func(t *testing.T) {
			paths, svc := setupWebhookServiceTestDB(t)
			sp115 := paths[models.SourceType115]

			minVideoSize := int64(1024 * 1024)
			boundRule := &models.DirectoryUploadRule{
				SyncPathId:        models.UintPtr(sp115.ID),
				AccountId:         sp115.AccountId,
				Name:              "bound-rule-override-" + act.name,
				SourceType:        models.SourceType115,
				Enabled:           true,
				MonitorPath:       t.TempDir(),
				RemoteRootPath:    sp115.RemotePath,
				StrmEnabled:       true,
				LocalStrmPath:     sp115.LocalPath,
				MinVideoSizeBytes: &minVideoSize,
			}
			if err := db.Db.Create(boundRule).Error; err != nil {
				t.Fatal(err)
			}

			itemA := WebhookFileItem{
				Action:   act.action,
				FileID:   "fid_rule_iso_a",
				PickCode: "pc_rule_iso_a",
				Path:     "/remote/rule-iso",
				FileName: "MovieA.mkv",
			}
			itemB := WebhookFileItem{
				Action:   act.action,
				FileID:   "fid_rule_iso_b",
				PickCode: "pc_rule_iso_b",
				Path:     "/remote/rule-iso",
				FileName: "MovieB.mkv",
			}

			batchRes, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
				SyncPathID: sp115.ID,
				Action:     act.action,
				Items:      []WebhookFileItem{itemA, itemB},
			})
			if err != nil || len(batchRes.Results) != 2 {
				t.Fatalf("submit rule-less batch (%s) failed: res=%+v err=%v", act.name, batchRes, err)
			}
			childAID := batchRes.Results[0].TaskID
			childBID := batchRes.Results[1].TaskID

			// 1. Direct helper guard: ruleID > 0 must never return a rule-less batch child; ruleID == 0 still matches.
			if foundTask, ok, findErr := findActiveWebhookBatchChildByItem(db.Db, sp115.ID, boundRule.ID, sp115.SourceType, act.taskType, false, false, itemA); findErr != nil || ok || foundTask != nil {
				t.Fatalf("findActiveWebhookBatchChildByItem with ruleID=%d must return nil/false: task=%+v ok=%v err=%v", boundRule.ID, foundTask, ok, findErr)
			}
			if foundTask, ok, findErr := findActiveWebhookBatchChildByItem(db.Db, sp115.ID, 0, sp115.SourceType, act.taskType, false, false, itemA); findErr != nil || !ok || foundTask == nil || foundTask.ID != childAID {
				t.Fatalf("findActiveWebhookBatchChildByItem with ruleID=0 should match childA=%d: task=%+v ok=%v err=%v", childAID, foundTask, ok, findErr)
			}

			// 2. Single-file webhook with bound directory_upload_rule_id alone must create its own rule-scoped task.
			boundOnlyRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				DirectoryUploadRuleID: models.UintPtr(boundRule.ID),
				WebhookFileItem:       itemA,
			})
			if err != nil {
				t.Fatalf("submit bound-rule single webhook (%s) failed: %v", act.name, err)
			}
			if boundOnlyRes.ReusedCount != 0 || boundOnlyRes.TaskIDs[0] == childAID {
				t.Fatalf("bound-rule single webhook (%s) must not reuse rule-less batch child %d: res=%+v", act.name, childAID, boundOnlyRes)
			}
			boundTaskA, err := models.GetStrmGenerationTaskByID(boundOnlyRes.TaskIDs[0])
			if err != nil || boundTaskA.ParentTaskId != 0 || boundTaskA.SyncPathId != sp115.ID ||
				boundTaskA.DirectoryUploadRuleId == nil || *boundTaskA.DirectoryUploadRuleId != boundRule.ID || boundTaskA.TaskType != act.taskType {
				t.Fatalf("bound-rule task A fields unexpected (%s): task=%+v err=%v", act.name, boundTaskA, err)
			}

			// Re-submitting with dual sync_path_id + directory_upload_rule_id reuses the bound-rule task (not batch child).
			boundDualReplay, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID:            sp115.ID,
				DirectoryUploadRuleID: models.UintPtr(boundRule.ID),
				WebhookFileItem:       itemA,
			})
			if err != nil || boundDualReplay.ReusedCount != 1 || boundDualReplay.TaskIDs[0] != boundTaskA.ID {
				t.Fatalf("bound-rule dual replay (%s) should reuse boundTaskA=%d: res=%+v err=%v", act.name, boundTaskA.ID, boundDualReplay, err)
			}

			// 3. Single-file webhook with dual sync_path_id + bound directory_upload_rule_id on itemB also creates its own rule-scoped task.
			boundDualRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID:            sp115.ID,
				DirectoryUploadRuleID: models.UintPtr(boundRule.ID),
				WebhookFileItem:       itemB,
			})
			if err != nil {
				t.Fatalf("submit dual bound-rule single webhook (%s) failed: %v", act.name, err)
			}
			if boundDualRes.ReusedCount != 0 || boundDualRes.TaskIDs[0] == childBID {
				t.Fatalf("dual bound-rule single webhook (%s) must not reuse rule-less batch child %d: res=%+v", act.name, childBID, boundDualRes)
			}
			boundTaskB, err := models.GetStrmGenerationTaskByID(boundDualRes.TaskIDs[0])
			if err != nil || boundTaskB.ParentTaskId != 0 || boundTaskB.SyncPathId != sp115.ID ||
				boundTaskB.DirectoryUploadRuleId == nil || *boundTaskB.DirectoryUploadRuleId != boundRule.ID {
				t.Fatalf("bound-rule task B fields unexpected (%s): task=%+v err=%v", act.name, boundTaskB, err)
			}

			// 4. Rule-less single-file webhook (ruleID == 0) must still reuse the matching active batch child.
			rulelessRes, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
				SyncPathID:      sp115.ID,
				WebhookFileItem: itemA,
			})
			if err != nil {
				t.Fatalf("submit rule-less single webhook (%s) failed: %v", act.name, err)
			}
			if rulelessRes.ReusedCount != 1 || rulelessRes.TaskIDs[0] != childAID {
				t.Fatalf("rule-less single webhook (%s) should still reuse active batch child %d: res=%+v", act.name, childAID, rulelessRes)
			}
		})
	}
}

func TestWebhookCrossModeDedupQueriesUseIndexesWithoutOR(t *testing.T) {
	paths, svc := setupWebhookServiceTestDB(t)
	sp := paths[models.SourceType115]

	if err := db.Db.Exec(
		"CREATE INDEX IF NOT EXISTS " + models.StrmGenerationActivePathNameIndexName +
			" ON strm_generation_tasks (sync_path_id, path, file_name) WHERE " + models.StrmGenerationActivePathPredicateSQL,
	).Error; err != nil {
		t.Fatalf("create partial index failed: %v", err)
	}

	// Seed historical completed noise rows plus active standalone and batch child tasks.
	hist := make([]models.StrmGenerationTask, 200)
	for i := range hist {
		hist[i] = models.StrmGenerationTask{
			Source:      models.StrmGenerationSourceWebhook,
			TaskType:    models.StrmGenerationTaskTypeFile,
			SyncPathId:  sp.ID,
			AccountId:   sp.AccountId,
			FileId:      fmt.Sprintf("fid_hist_plan_%03d", i),
			PickCode:    fmt.Sprintf("pc_hist_plan_%03d", i),
			Path:        fmt.Sprintf("/remote/hist-%02d", i%10),
			FileName:    fmt.Sprintf("hist_%03d.mkv", i),
			Status:      models.StrmGenerationStatusCompleted,
			RequestHash: fmt.Sprintf("archived:plan:%d", i),
		}
	}
	if err := db.Db.CreateInBatches(&hist, 100).Error; err != nil {
		t.Fatalf("seed historical tasks failed: %v", err)
	}

	ctx := context.Background()
	batchRes, err := svc.SubmitWebhookFileBatch(ctx, WebhookFileBatchRequest{
		SyncPathID: sp.ID,
		Items: []WebhookFileItem{
			{FileID: "fid_plan_bc_1", PickCode: "pc_plan_bc_1", Path: "/remote/plan", FileName: "bc1.mkv"},
			{FileID: "fid_plan_bc_2", PickCode: "pc_plan_bc_2", Path: "/remote/plan", FileName: "bc2.mkv"},
		},
	})
	if err != nil || len(batchRes.Results) != 2 {
		t.Fatalf("seed active batch failed: res=%+v err=%v", batchRes, err)
	}

	s1, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{FileID: "fid_plan_sa_1", PickCode: "pc_plan_sa_1", Path: "/remote/plan", FileName: "sa1.mkv"},
	})
	if err != nil {
		t.Fatalf("seed standalone 1 failed: %v", err)
	}
	s2, err := svc.SubmitWebhookFile(ctx, WebhookFileRequest{
		SyncPathID:      sp.ID,
		WebhookFileItem: WebhookFileItem{FileID: "fid_plan_sa_2", PickCode: "pc_plan_sa_2", Path: "/remote/plan", FileName: "sa2.mkv"},
	})
	if err != nil {
		t.Fatalf("seed standalone 2 failed: %v", err)
	}

	type capturedSQL struct {
		sql  string
		vars []any
	}
	var captured []capturedSQL
	const cbName = "test:webhook_dedup_capture_sql"
	if err := db.Db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "strm_generation_tasks") {
			varsCopy := make([]any, len(tx.Statement.Vars))
			copy(varsCopy, tx.Statement.Vars)
			captured = append(captured, capturedSQL{sql: tx.Statement.SQL.String(), vars: varsCopy})
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Db.Callback().Query().Remove(cbName) })

	explainPlan := func(q capturedSQL) string {
		rows, err := db.Db.Raw("EXPLAIN QUERY PLAN "+q.sql, q.vars...).Rows()
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN failed for %q: %v", q.sql, err)
		}
		defer rows.Close()
		var out strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			out.WriteString(detail)
			out.WriteByte('\n')
		}
		return out.String()
	}

	// 1. findActiveWebhookBatchChildByItem: file_id hit skips path query and uses file_id index.
	captured = nil
	matchedChild, ok, err := findActiveWebhookBatchChildByItem(db.Db, sp.ID, 0, models.SourceType115, models.StrmGenerationTaskTypeFile, false, false, WebhookFileItem{
		FileID:   "fid_plan_bc_1",
		PickCode: "pc_plan_bc_1",
		Path:     "/remote/plan",
		FileName: "bc1.mkv",
	})
	if err != nil || !ok || matchedChild.ID != batchRes.Results[0].TaskID {
		t.Fatalf("batch child file_id lookup failed: task=%+v ok=%v err=%v", matchedChild, ok, err)
	}
	if len(captured) != 1 {
		t.Fatalf("expected 1 SQL on file_id hit, got %d", len(captured))
	}
	if strings.Contains(captured[0].sql, "OR (path") {
		t.Fatalf("unexpected OR predicate in SQL: %s", captured[0].sql)
	}
	if plan := explainPlan(captured[0]); !strings.Contains(plan, "idx_strm_generation_tasks_file_id") {
		t.Fatalf("expected file_id index in plan, got:\n%s", plan)
	}

	// 2. findActiveWebhookBatchChildByItem: path+file_name fallback hits partial index idx_strm_gen_active_path_name.
	captured = nil
	matchedChild, ok, err = findActiveWebhookBatchChildByItem(db.Db, sp.ID, 0, models.SourceType115, models.StrmGenerationTaskTypeFile, false, false, WebhookFileItem{
		PickCode: "pc_plan_bc_2",
		Path:     "/remote/plan",
		FileName: "bc2.mkv",
	})
	if err != nil || !ok || matchedChild.ID != batchRes.Results[1].TaskID {
		t.Fatalf("batch child path lookup failed: task=%+v ok=%v err=%v", matchedChild, ok, err)
	}
	if len(captured) != 1 {
		t.Fatalf("expected 1 SQL on path-only lookup, got %d", len(captured))
	}
	if plan := explainPlan(captured[0]); !strings.Contains(plan, models.StrmGenerationActivePathNameIndexName) {
		t.Fatalf("expected %s in plan, got:\n%s", models.StrmGenerationActivePathNameIndexName, plan)
	}

	// 3. findActiveStandaloneTasksForBatchItems: mixed file_id + path-only + miss executes 2 split queries using both indexes.
	captured = nil
	matchedMap, err := findActiveStandaloneTasksForBatchItems(db.Db, sp.ID, 0, models.SourceType115, false, false, []preparedBatchItem{
		{index: 0, taskType: models.StrmGenerationTaskTypeFile, item: WebhookFileItem{FileID: "fid_plan_sa_1", PickCode: "pc_plan_sa_1", Path: "/remote/plan", FileName: "sa1.mkv"}},
		{index: 1, taskType: models.StrmGenerationTaskTypeFile, item: WebhookFileItem{PickCode: "pc_plan_sa_2", Path: "/remote/plan", FileName: "sa2.mkv"}},
		{index: 2, taskType: models.StrmGenerationTaskTypeFile, item: WebhookFileItem{Path: "/remote/plan", FileName: "missing.mkv"}},
	})
	if err != nil {
		t.Fatalf("findActiveStandaloneTasksForBatchItems failed: %v", err)
	}
	if len(matchedMap) != 2 || matchedMap[0].ID != s1.TaskIDs[0] || matchedMap[1].ID != s2.TaskIDs[0] {
		t.Fatalf("unexpected standalone matches: %+v want 0->%d 1->%d", matchedMap, s1.TaskIDs[0], s2.TaskIDs[0])
	}
	if len(captured) != 2 {
		t.Fatalf("expected 2 split SQL queries for mixed batch, got %d", len(captured))
	}
	for _, q := range captured {
		if strings.Contains(q.sql, "OR (path") {
			t.Fatalf("unexpected OR predicate in batch dedup SQL: %s", q.sql)
		}
	}
	if plan := explainPlan(captured[0]); !strings.Contains(plan, "idx_strm_generation_tasks_file_id") {
		t.Fatalf("expected file_id index in batch query 1 plan, got:\n%s", plan)
	}
	if plan := explainPlan(captured[1]); !strings.Contains(plan, models.StrmGenerationActivePathNameIndexName) {
		t.Fatalf("expected %s in batch query 2 plan, got:\n%s", models.StrmGenerationActivePathNameIndexName, plan)
	}
}
