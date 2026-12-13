package syncstrm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
