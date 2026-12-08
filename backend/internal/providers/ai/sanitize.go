package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	thinkBlockPattern   = regexp.MustCompile(`(?is)<think\b[^>]*>.*?</think>`)
	thinkClosePattern   = regexp.MustCompile(`(?i)</think>`)
	thinkOpenPattern    = regexp.MustCompile(`(?is)<think\b[^>]*>.*$`)
	markdownFenceRegexp = regexp.MustCompile("(?s)```[^\\r\\n`]*\\r?\\n(.*?)```")
	inlineFenceRegexp   = regexp.MustCompile("(?s)```(.*?)```")
)

// MediaInfoResult 表示 AI 从文件名或目录名中提取出的媒体基础信息。
type MediaInfoResult struct {
	Name    string `json:"name"`
	Year    int    `json:"year"`
	Season  int    `json:"season,omitempty"`
	Episode int    `json:"episode,omitempty"`
	Type    string `json:"type,omitempty"`
}

// UnmarshalJSON 兼容模型返回的整数、数字字符串或 null 字段值。
func (m *MediaInfoResult) UnmarshalJSON(data []byte) error {
	var raw struct {
		Name    string          `json:"name"`
		Year    json.RawMessage `json:"year"`
		Season  json.RawMessage `json:"season"`
		Episode json.RawMessage `json:"episode"`
		Type    string          `json:"type"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	year, err := parseFlexibleInt(raw.Year)
	if err != nil {
		return fmt.Errorf("解析 year 字段失败：%w", err)
	}
	season, err := parseFlexibleInt(raw.Season)
	if err != nil {
		return fmt.Errorf("解析 season 字段失败：%w", err)
	}
	episode, err := parseFlexibleInt(raw.Episode)
	if err != nil {
		return fmt.Errorf("解析 episode 字段失败：%w", err)
	}
	m.Name = strings.TrimSpace(raw.Name)
	m.Year = year
	m.Season = season
	m.Episode = episode
	m.Type = strings.TrimSpace(raw.Type)
	return nil
}

func parseFlexibleInt(raw json.RawMessage) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, nil
	}
	var intVal int
	if err := json.Unmarshal(trimmed, &intVal); err == nil {
		return intVal, nil
	}
	var floatVal float64
	if err := json.Unmarshal(trimmed, &floatVal); err == nil {
		return int(floatVal), nil
	}
	var strVal string
	if err := json.Unmarshal(trimmed, &strVal); err == nil {
		s := strings.TrimSpace(strVal)
		if s == "" || strings.EqualFold(s, "null") || strings.EqualFold(s, "unknown") || s == "未知" {
			return 0, nil
		}
		parsed, err := strconv.Atoi(s)
		if err != nil {
			return 0, err
		}
		return parsed, nil
	}
	return 0, fmt.Errorf("无效的数字值")
}

// SanitizeResponseText 清理模型响应中的思考过程（<think>...</think>）与首尾空白。
func SanitizeResponseText(raw string) string {
	cleaned := thinkBlockPattern.ReplaceAllString(raw, "")
	// 部分推理模板会把 <think> 放在提示词前缀，仅在输出中出现闭合 </think>，此时取最后一个 </think> 之后的正文。
	if locs := thinkClosePattern.FindAllStringIndex(cleaned, -1); len(locs) > 0 {
		last := locs[len(locs)-1]
		cleaned = cleaned[last[1]:]
	}
	// 清理尾部未闭合的 <think> 推理块，避免其中内容干扰 JSON 提取。
	cleaned = thinkOpenPattern.ReplaceAllString(cleaned, "")
	return strings.TrimSpace(cleaned)
}

// ExtractJSONObject 从文本中提取首个括号平衡的 JSON 对象子串，正确跳过字符串字面量内的花括号。
func ExtractJSONObject(raw string) (string, bool) {
	objects := extractAllJSONObjects(raw)
	for _, candidate := range objects {
		if json.Valid([]byte(candidate)) {
			return candidate, true
		}
	}
	return "", false
}

func looksLikeJSONObjectStart(raw string, pos int) bool {
	for j := pos + 1; j < len(raw); j++ {
		switch raw[j] {
		case ' ', '\t', '\r', '\n':
			continue
		case '"', '}':
			return true
		default:
			return false
		}
	}
	return false
}

func findBalancedJSONObject(raw string, start int) (int, bool) {
	depth := 0
	inString := false
	escaped := false

	for i := start; i < len(raw); i++ {
		ch := raw[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func extractAllJSONObjects(raw string) []string {
	lastClose := strings.LastIndexByte(raw, '}')
	if lastClose < 0 {
		return nil
	}
	var objects []string
	for i := 0; i < lastClose; i++ {
		if raw[i] != '{' || !looksLikeJSONObjectStart(raw, i) {
			continue
		}
		end, ok := findBalancedJSONObject(raw, i)
		if !ok {
			continue
		}
		candidate := raw[i:end]
		if !json.Valid([]byte(candidate)) {
			continue
		}
		objects = append(objects, candidate)
		i = end - 1
	}
	return objects
}

// ParseMediaInfoJSON 清洗 AI 文本响应（支持 <think>、Markdown 代码块与解释性包裹文字）并反序列化为 MediaInfoResult。
func ParseMediaInfoJSON(raw string) (*MediaInfoResult, error) {
	cleaned := SanitizeResponseText(raw)
	if cleaned == "" {
		return nil, errors.New("AI 响应内容为空")
	}

	// 快速路径：正文直接是合法 JSON 对象。
	if strings.HasPrefix(cleaned, "{") && strings.HasSuffix(cleaned, "}") {
		if result, ok := tryUnmarshalMediaInfo(cleaned); ok {
			return result, nil
		}
	}

	// 优先从 Markdown 代码块中解析 JSON。
	if result, ok := parseFromCodeFences(cleaned); ok {
		return result, nil
	}

	// 回退到扫描正文中的所有平衡 JSON 对象。
	if result, ok := parseFromBalancedObjects(cleaned); ok {
		return result, nil
	}

	return nil, fmt.Errorf("解析 AI JSON 响应失败，无法从响应中提取有效 JSON 对象（片段：%q）", truncatePreview(cleaned, 120))
}

func parseFromCodeFences(text string) (*MediaInfoResult, bool) {
	var fallback *MediaInfoResult
	for _, pattern := range []*regexp.Regexp{markdownFenceRegexp, inlineFenceRegexp} {
		matches := pattern.FindAllStringSubmatch(text, -1)
		for _, match := range matches {
			if len(match) < 2 {
				continue
			}
			inner := strings.TrimSpace(match[1])
			if inner == "" {
				continue
			}
			if result, ok := tryUnmarshalMediaInfo(inner); ok {
				if result.Name != "" {
					return result, true
				}
				if fallback == nil {
					fallback = result
				}
				continue
			}
			if result, ok := parseFromBalancedObjects(inner); ok {
				if result.Name != "" {
					return result, true
				}
				if fallback == nil {
					fallback = result
				}
			}
		}
	}
	return fallback, fallback != nil
}

func parseFromBalancedObjects(text string) (*MediaInfoResult, bool) {
	var fallback *MediaInfoResult
	for _, candidate := range extractAllJSONObjects(text) {
		result, ok := tryUnmarshalMediaInfo(candidate)
		if !ok {
			continue
		}
		if result.Name != "" {
			return result, true
		}
		if fallback == nil {
			fallback = result
		}
	}
	return fallback, fallback != nil
}

func tryUnmarshalMediaInfo(candidate string) (*MediaInfoResult, bool) {
	trimmed := strings.TrimSpace(candidate)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil, false
	}
	var result MediaInfoResult
	if err := json.Unmarshal([]byte(trimmed), &result); err != nil {
		return nil, false
	}
	return &result, true
}

func truncatePreview(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "..."
}
