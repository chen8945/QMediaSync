package directoryops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"gorm.io/gorm"

	"qmediasync/internal/cloud/clients"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	scrapeconfig "qmediasync/internal/scrape/config"
	"qmediasync/internal/validation"
)

func (service *Service) executeScrapeSave(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	result := Result{Message: "刮削目录已保存"}
	if operation.Committed {
		return service.resumeCommitted(ctx, operation, models.ApplyScrapeCron)
	}
	var req scrapeconfig.SaveCommand
	if err := json.Unmarshal([]byte(operation.Payload), &req); err != nil {
		return result, err
	}
	var err error
	if req.ID > 0 {
		old, readErr := models.ReadScrapePath(ctx, req.ID)
		if readErr != nil {
			message, code := "读取刮削目录失败", "INTERNAL_ERROR"
			if errors.Is(readErr, gorm.ErrRecordNotFound) {
				message, code = "刮削目录不存在", "SCRAPE_PATH_NOT_FOUND"
			}
			return Result{Message: message, ErrorCode: code}, readErr
		}
		err = req.ValidateUpdate(old)
	} else {
		err = req.ValidateCreate()
	}
	if err != nil {
		return Result{Message: err.Error(), ErrorCode: "INVALID_REQUEST"}, err
	}
	path, account, err := prepareScrapePath(ctx, req)
	if err != nil {
		result := scrapeLookupFailure(err, account != nil)
		return result, err
	}
	if err := service.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := path.SaveWithDB(tx); err != nil {
			return err
		}
		result.Data = map[string]any{"id": path.ID}
		if err := operation.Checkpoint(tx, result); err != nil {
			return err
		}
		return models.EnqueueDirectoryApplications(tx, models.ApplyScrapeCron)
	}); err != nil {
		return Result{Message: "保存刮削目录失败", ErrorCode: "DATABASE_SAVE_FAILED"}, err
	}
	return result, nil
}

// prepareScrapePath 解析刮削配置，非本地源校验账号存在性与网盘类型，115 目录保留实际网盘查询。
func prepareScrapePath(ctx context.Context, req scrapeconfig.SaveCommand) (*models.ScrapePath, *models.Account, error) {
	path := req.ToModel()
	if path.SourceType == models.SourceTypeLocal {
		return &path, nil, nil
	}
	account, err := models.ReadAccount(ctx, path.AccountId)
	if err != nil {
		return nil, nil, err
	}
	if account.SourceType != path.SourceType {
		return nil, nil, validation.New("account_id", "账号类型与刮削源类型不一致")
	}
	if path.SourceType != models.SourceType115 {
		return &path, account, nil
	}
	path.SourcePath, err = clients.GetPathByPathFileIDContext(ctx, account, path.SourcePathId)
	if err != nil {
		return nil, account, helpers.WithLogSecrets(fmt.Errorf("查询来源目录失败：%w", err), account.Token, account.RefreshToken, account.Password)
	}
	if path.SourcePath == "" {
		return nil, account, fmt.Errorf("来源目录不存在：%w", gorm.ErrRecordNotFound)
	}
	if path.DestPathId != "" {
		path.DestPath, err = clients.GetPathByPathFileIDContext(ctx, account, path.DestPathId)
		if err != nil {
			return nil, account, helpers.WithLogSecrets(fmt.Errorf("查询目标目录失败：%w", err), account.Token, account.RefreshToken, account.Password)
		}
		if path.DestPath == "" {
			return nil, account, fmt.Errorf("目标目录不存在：%w", gorm.ErrRecordNotFound)
		}
	}
	return &path, account, nil
}

func (service *Service) executeScrapeDelete(ctx context.Context, operation *models.DirectoryOperation) (Result, error) {
	if operation.Committed {
		return service.resumeCommitted(ctx, operation, models.ApplyScrapeCron)
	}
	result := Result{Message: "刮削目录已删除"}
	if err := service.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := models.DeleteScrapePathWithDB(tx, operation.TargetID); err != nil {
			return err
		}
		if err := operation.Checkpoint(tx, result); err != nil {
			return err
		}
		return models.EnqueueDirectoryApplications(tx, models.ApplyScrapeCron)
	}); err != nil {
		return Result{Message: "删除刮削目录失败", ErrorCode: "INTERNAL_ERROR"}, err
	}
	return result, nil
}

func scrapeLookupFailure(err error, upstream bool) Result {
	if fieldErr, ok := errors.AsType[validation.Error](err); ok {
		result := Result{Message: fieldErr.Error(), ErrorCode: "INVALID_REQUEST"}
		if fieldErr.Field != "" {
			result.FieldErrors = []map[string]string{{"field": fieldErr.Field, "message": fieldErr.Message}}
		}
		return result
	}
	result := Result{Message: "保存刮削目录失败，请查看运行日志", ErrorCode: "INTERNAL_ERROR"}
	if upstream {
		result.Message, result.ErrorCode = "查询网盘目录失败，请检查账号和运行日志", "UPSTREAM_ERROR"
		switch {
		case errors.Is(err, context.Canceled):
			result.ErrorCode = "REQUEST_CANCELED"
		case errors.Is(err, context.DeadlineExceeded):
			result.ErrorCode = "UPSTREAM_TIMEOUT"
		default:
			if networkErr, ok := errors.AsType[net.Error](err); ok && networkErr.Timeout() {
				result.ErrorCode = "UPSTREAM_TIMEOUT"
			} else if apiErr, ok := errors.AsType[*v115open.OpenAPIError](err); ok {
				switch {
				case apiErr.HTTPStatus == 401 || v115open.IsRefreshTokenDead(err) || apiErr.Code == v115open.ACCESS_TOKEN_AUTH_FAIL || apiErr.Code == v115open.ACCESS_TOKEN_EXPIRY_CODE || apiErr.Code == v115open.ACCESS_AUTH_INVALID:
					result.Message, result.ErrorCode = "网盘访问凭据无效，请重新授权", "UPSTREAM_CREDENTIALS_INVALID"
				case v115open.IsRateLimited(err):
					result.Message, result.ErrorCode = "网盘访问频率受限，请稍后重试", "UPSTREAM_RATE_LIMITED"
				}
			}
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if upstream {
			result.Message, result.ErrorCode = "来源或目标目录不存在", "RESOURCE_NOT_FOUND"
		} else {
			result.Message, result.ErrorCode = "账号不存在", "ACCOUNT_NOT_FOUND"
		}
	}
	return result
}
