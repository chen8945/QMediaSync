package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
			Mtime:    1700000900,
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
		Mtime:       1700001000,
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
