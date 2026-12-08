package tmdb

// MovieGenres 是 TMDB 电影分类常量列表。
var MovieGenres = []Genre{
	{ID: 28, Name: "动作"},
	{ID: 12, Name: "冒险"},
	{ID: 16, Name: "动画"},
	{ID: 35, Name: "喜剧"},
	{ID: 80, Name: "犯罪"},
	{ID: 99, Name: "纪录"},
	{ID: 18, Name: "剧情"},
	{ID: 10751, Name: "家庭"},
	{ID: 14, Name: "奇幻"},
	{ID: 36, Name: "历史"},
	{ID: 27, Name: "恐怖"},
	{ID: 10402, Name: "音乐"},
	{ID: 9648, Name: "悬疑"},
	{ID: 10749, Name: "爱情"},
	{ID: 878, Name: "科幻"},
	{ID: 10770, Name: "电视电影"},
	{ID: 53, Name: "惊悚"},
	{ID: 10752, Name: "战争"},
	{ID: 37, Name: "西部"},
}

// TvshowGenres 是 TMDB 电视剧分类常量列表。
var TvshowGenres = []Genre{
	{ID: 10759, Name: "动作与冒险"},
	{ID: 16, Name: "动画"},
	{ID: 35, Name: "喜剧"},
	{ID: 80, Name: "犯罪"},
	{ID: 99, Name: "纪录片"},
	{ID: 18, Name: "剧情"},
	{ID: 10751, Name: "家庭"},
	{ID: 10762, Name: "儿童"},
	{ID: 9648, Name: "悬疑"},
	{ID: 10763, Name: "新闻"},
	{ID: 10764, Name: "真人秀"},
	{ID: 10765, Name: "科幻与奇幻"},
	{ID: 10766, Name: "肥皂剧"},
	{ID: 10767, Name: "脱口秀"},
	{ID: 10768, Name: "战争与政治"},
	{ID: 37, Name: "西部片"},
}

// 默认语言
const DEFAULT_TMDB_LANGUAGE = "zh-CN"

// 备用语言
const BACKUP_TMDB_LANGUAGE = "en-US"

// 默认 TMDB 图片语言
const DEFAULT_TMDB_IMAGE_LANGUAGE = "en-US"

// 默认 TMDB API URL
const DEFAULT_TMDB_API_URL = "https://api.tmdb.org"

// 默认 TMDB 图片 URL
const DEFAULT_TMDB_IMAGE_URL = "https://image.tmdb.org"
