package scrape

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/flosch/pongo2/v6"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type noopTemplateLoader struct{}

func (noopTemplateLoader) Abs(_, name string) string {
	return name
}

func (noopTemplateLoader) Get(string) (io.Reader, error) {
	return nil, errors.New("命名模板禁止加载外部文件")
}

const (
	maxRawTemplateBytes      = 4096
	maxRenderedTemplateBytes = 4096
)

var (
	errTemplateInputTooLong  = errors.New("命名模板长度超过最大限制")
	errTemplateOutputTooLong = errors.New("命名模板渲染结果超过最大长度限制")
)

type limitedTemplateWriter struct {
	buf      strings.Builder
	limit    int
	exceeded bool
}

func (w *limitedTemplateWriter) Write(p []byte) (int, error) {
	if w.exceeded || len(p) > w.limit-w.buf.Len() {
		w.exceeded = true
		panic(errTemplateOutputTooLong)
	}
	return w.buf.Write(p)
}

func (w *limitedTemplateWriter) WriteString(s string) (int, error) {
	if w.exceeded || len(s) > w.limit-w.buf.Len() {
		w.exceeded = true
		panic(errTemplateOutputTooLong)
	}
	return w.buf.WriteString(s)
}

// scrapeTemplateSet 为刮削命名模板隔离专用 pongo2.TemplateSet：
// 绑定始终拒绝读盘的 noopTemplateLoader 并禁用文件加载、宏、循环、赋值、缓冲与随机文本标签及无界/易 panic 过滤器，阻断 SSTI 与 OOM/panic DoS。
var scrapeTemplateSet = func() *pongo2.TemplateSet {
	set := pongo2.NewSet("scrape-naming", noopTemplateLoader{})
	for _, tag := range []string{
		"ssi", "include", "extends", "import", "macro", "lorem",
		"for", "set", "with", "filter", "spaceless", "ifchanged", "cycle", "widthratio", "block",
	} {
		if err := set.BanTag(tag); err != nil {
			panic(fmt.Sprintf("禁用刮削模板标签 %s 失败：%v", tag, err))
		}
	}
	for _, filter := range []string{
		"center", "ljust", "rjust",
		"stringformat", "floatformat",
		"truncatechars", "truncatechars_html",
		"truncatewords", "truncatewords_html",
		"join", "escapejs", "addslashes",
		"urlize", "urlizetrunc", "wordwrap",
	} {
		if err := set.BanFilter(filter); err != nil {
			panic(fmt.Sprintf("禁用刮削模板过滤器 %s 失败：%v", filter, err))
		}
	}
	return set
}()

// 单花括号的变量占位符，只匹配纯字母和下划线，避免误伤 {tmdbid-157336} 这类输出。
var templateVarPattern = regexp.MustCompile(`\{[A-Za-z_]+\}`)

func isNewTemplateSyntax(template string) bool {
	hasIf := strings.Contains(template, "{% if")
	hasVariable := strings.Contains(template, "{{") && strings.Contains(template, "}}")
	return hasIf || hasVariable
}

func buildTemplateContext(sm *models.ScrapeMediaFile) pongo2.Context {
	ctx := pongo2.Context{
		"title":         sm.Name,
		"year":          sm.Year,
		"tmdbid":        sm.TmdbId,
		"videoFormat":   sm.Resolution,
		"edition":       sm.ResolutionLevel,
		"fileExt":       sm.VideoExt,
		"original_name": sm.VideoFilename,
	}

	if sm.Media != nil {
		ctx["original_title"] = sm.Media.OriginalName
		ctx["original_language"] = sm.Media.OriginalLanguage
		ctx["imdbid"] = sm.Media.ImdbId
		ctx["runtime"] = sm.Media.RuntimeMinutes
		ctx["overview"] = sm.Media.Overview
		ctx["vote_average"] = sm.Media.VoteAverage

		if sm.VideoCodec != nil {
			ctx["videoCodec"] = sm.VideoCodec.Codec
		}

		if len(sm.AudioCodec) > 0 {
			ctx["audioCodec"] = sm.AudioCodec[0].Codec
		}

		actorCount := len(sm.Media.Actors)
		if actorCount >= 3 {
			ctx["actors"] = "多人演员"
		} else if actorCount > 1 {
			actorNames := make([]string, 0, actorCount)
			for _, actor := range sm.Media.Actors {
				actorNames = append(actorNames, actor.Name)
			}
			ctx["actors"] = strings.Join(actorNames, ", ")
		} else if actorCount == 1 {
			ctx["actors"] = sm.Media.Actors[0].Name
		} else {
			ctx["actors"] = ""
		}
		// {{actor}} 是历史文档中的写法，取值与 {{actors}} 相同。
		ctx["actor"] = ctx["actors"]

		if sm.Media.Num != "" {
			ctx["num"] = sm.Media.Num
		}
	}

	if sm.MediaType == models.MediaTypeTvShow {
		ctx["season"] = sm.SeasonNumber
		ctx["episode"] = sm.EpisodeNumber

		if sm.SeasonNumber >= 0 && sm.EpisodeNumber > 0 {
			ctx["season_episode"] = fmt.Sprintf("S%02dE%02d", sm.SeasonNumber, sm.EpisodeNumber)
		}

		if sm.MediaEpisode != nil {
			ctx["episode_title"] = sm.MediaEpisode.EpisodeName
		}

		if sm.MediaSeason != nil {
			ctx["season_year"] = sm.MediaSeason.Year
		} else if sm.MediaEpisode != nil {
			ctx["season_year"] = sm.MediaEpisode.Year
		}
	}

	return ctx
}

func executeNewTemplate(sm *models.ScrapeMediaFile, template string) (out string, err error) {
	if len(template) > maxRawTemplateBytes {
		return "", errTemplateInputTooLong
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			if recErr, ok := recovered.(error); ok && errors.Is(recErr, errTemplateOutputTooLong) {
				out = ""
				err = errTemplateOutputTooLong
				return
			}
			out = ""
			err = fmt.Errorf("新模板渲染触发异常：%v", recovered)
		}
	}()
	ctx := buildTemplateContext(sm)
	tpl, err := scrapeTemplateSet.FromString(template)
	if err != nil {
		return "", fmt.Errorf("新模板解析失败：%w", err)
	}
	writer := limitedTemplateWriter{limit: maxRenderedTemplateBytes}
	if err := tpl.ExecuteWriterUnbuffered(ctx, &writer); err != nil {
		return "", err
	}
	if writer.exceeded {
		return "", errTemplateOutputTooLong
	}
	return writer.buf.String(), nil
}

func renderNewTemplate(sm *models.ScrapeMediaFile, template string) string {
	out, err := executeNewTemplate(sm, template)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("新模板渲染失败：%v", err)
		}
		return ""
	}
	return out
}

// replaceNewSyntaxVars 用新语法的变量取值补齐旧语法里残留的单花括号变量，例如 {videoFormat}。
// 旧语法专有的格式（{tmdb_id}、{bitrate}、{season_number} 等）在此之前已经替换完成，
// 这里只处理仍然残留的占位符，取不到值的占位符原样返回。
func replaceNewSyntaxVars(sm *models.ScrapeMediaFile, name string) string {
	ctx := buildTemplateContext(sm)
	return templateVarPattern.ReplaceAllStringFunc(name, func(placeholder string) string {
		value, ok := ctx[strings.Trim(placeholder, "{}")]
		if !ok {
			return placeholder
		}
		return formatTemplateValue(value)
	})
}

// formatTemplateValue 将模板变量取值格式化为字符串，浮点数与新语法（pongo2）的输出保持一致。
func formatTemplateValue(value any) string {
	if number, ok := value.(float64); ok {
		return fmt.Sprintf("%f", number)
	}
	return fmt.Sprintf("%v", value)
}

// GenerateNameByTemplateOrKeep 渲染命名模板，渲染结果为空时回退到 fallback。
// 模板变量全部取不到值时（例如媒体类型为其他但 NFO 里没有番号和演员），
// 与“模板留空保留原名称”保持一致的行为，而不是生成只剩扩展名的文件或退回目标根目录。
func GenerateNameByTemplateOrKeep(sm *models.ScrapeMediaFile, template, fallback string) string {
	name := helpers.SanitizePathSegments(GenerateNameByTemplate(sm, template))
	if name != "" {
		return name
	}
	keep := helpers.SanitizePathSegments(fallback)
	if keep == "" {
		keep = strings.TrimSuffix(filepath.Base(sm.VideoFilename), filepath.Ext(sm.VideoFilename))
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Warnf("命名模板 %s 的变量全部为空，保留原名称：%s，视频文件：%s", template, keep, sm.VideoFilename)
	}
	return keep
}

// GenerateNameByTemplate 按旧语法或 pongo2 新语法渲染刮削命名模板。
func GenerateNameByTemplate(sm *models.ScrapeMediaFile, template string) string {
	if sm == nil {
		return ""
	}
	if template == "" {
		template = "{title} ({year})"
	}

	if isNewTemplateSyntax(template) {
		return renderNewTemplate(sm, template)
	}

	newName := strings.ReplaceAll(template, "{title}", sm.Name)
	newName = strings.ReplaceAll(newName, "{year}", strconv.Itoa(sm.Year))
	if sm.Resolution != "" {
		newName = strings.ReplaceAll(newName, "{resolution}", sm.Resolution)
	} else {
		newName = strings.ReplaceAll(newName, "{resolution}", "")
	}
	if sm.ResolutionLevel != "" {
		newName = strings.ReplaceAll(newName, "{resolution_level}", sm.ResolutionLevel)
	} else {
		newName = strings.ReplaceAll(newName, "{resolution_level}", "")
	}
	if sm.VideoCodec != nil && sm.VideoCodec.Bitrate != 0 {
		newName = strings.ReplaceAll(newName, "{bitrate}", fmt.Sprintf("%dMbps", sm.VideoCodec.Bitrate/1000000))
	} else {
		newName = strings.ReplaceAll(newName, "{bitrate}", "")
	}
	if sm.TmdbId != 0 {
		newName = strings.ReplaceAll(newName, "{tmdb_id}", fmt.Sprintf("{tmdbid-%d}", sm.TmdbId))
	} else {
		newName = strings.ReplaceAll(newName, "{tmdb_id}", "")
	}
	// 处理 original_title（原始标题）
	if sm.Media != nil && sm.Media.OriginalName != "" {
		newName = strings.ReplaceAll(newName, "{original_title}", sm.Media.OriginalName)
	} else {
		newName = strings.ReplaceAll(newName, "{original_title}", "")
	}
	// 处理 original_name（原始文件名）
	if sm.VideoFilename != "" {
		newName = strings.ReplaceAll(newName, "{original_name}", sm.VideoFilename)
	} else {
		newName = strings.ReplaceAll(newName, "{original_name}", "")
	}
	// 处理演员，{actors} 是当前变量名，{actor} 是历史文档中的写法，两者取值相同
	actorName := ""
	if sm.Media != nil && len(sm.Media.Actors) > 0 {
		if len(sm.Media.Actors) >= 3 {
			actorName = "多人演员"
		} else {
			actorNames := make([]string, 0, len(sm.Media.Actors))
			for _, actor := range sm.Media.Actors {
				actorNames = append(actorNames, actor.Name)
			}
			actorName = strings.Join(actorNames, ", ")
		}
	}
	// {actors} 必须先替换，否则 {actors} 会被 {actor} 的替换切成 "演员s"
	newName = strings.ReplaceAll(newName, "{actors}", actorName)
	newName = strings.ReplaceAll(newName, "{actor}", actorName)
	if sm.Media != nil && sm.Media.Num != "" {
		newName = strings.ReplaceAll(newName, "{num}", sm.Media.Num)
	} else {
		newName = strings.ReplaceAll(newName, "{num}", "")
	}
	if sm.MediaType == models.MediaTypeTvShow {
		if sm.SeasonNumber >= 0 {
			newName = strings.ReplaceAll(newName, "{season_number}", fmt.Sprintf("%d", sm.SeasonNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{season_number}", "")
		}
		if sm.EpisodeNumber > 0 {
			newName = strings.ReplaceAll(newName, "{episode_number}", fmt.Sprintf("%d", sm.EpisodeNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{episode_number}", "")
		}
		if sm.SeasonNumber >= 0 && sm.EpisodeNumber > 0 {
			newName = strings.ReplaceAll(newName, "{season_episode}", fmt.Sprintf("S%02dE%02d", sm.SeasonNumber, sm.EpisodeNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{season_episode}", "")
		}
		if sm.MediaEpisode != nil && sm.MediaEpisode.EpisodeName != "" {
			newName = strings.ReplaceAll(newName, "{episode_name}", sm.MediaEpisode.EpisodeName)
		} else {
			newName = strings.ReplaceAll(newName, "{episode_name}", "")
		}
	}
	// 旧语法残留的占位符可能是新语法的变量名，用同一份取值补齐；
	// 仍然取不到值的占位符原样保留，只记录日志，避免改变既有模板的输出。
	if templateVarPattern.MatchString(newName) {
		newName = replaceNewSyntaxVars(sm, newName)
		if unresolved := templateVarPattern.FindAllString(newName, -1); len(unresolved) > 0 && helpers.AppLogger != nil {
			helpers.AppLogger.Warnf("命名模板 %s 中的变量 %s 无法取值，已原样保留", template, strings.Join(unresolved, "、"))
		}
	}
	return newName
}
