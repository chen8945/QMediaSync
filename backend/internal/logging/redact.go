package logging

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	UnsafeSensitiveLogEnv = "QMS_UNSAFE_SENSITIVE_LOG"
	SensitiveLogMask      = "******"
	redactedLogValue      = SensitiveLogMask
)

var (
	sensitiveLogQuotedRegexp           = regexp.MustCompile(`(?i)["']?(?:(?:x-api-|api_?)key|(?:x-emby-)?authorization|(?:x-emby-|access_|refresh_|auth_|csrf_|x-csrf-|security)?token|password|accesskeysecrett?|(?:set-)?cookie)["']?\s*:\s*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')`)
	sensitiveLogMediaBrowserAuthRegexp = regexp.MustCompile(`(?i)\b(?:x-emby-)?authorization\b\s*[:=]\s*MediaBrowser\s+Token="([^"]*)"`)
	sensitiveLogAuthRegexp             = regexp.MustCompile(`(?i)\b(?:x-emby-)?authorization\b\s*[:=]\s*(?:(?:Bearer|Basic|Token)\s+)?(\[[^\]]*\]|"[^"]*"|'[^']*'|[^\s&,;\]\}]+)`)
	sensitiveLogCookieHeaderRegexp     = regexp.MustCompile(`(?i)\b(?:set-)?cookie\b\s*:\s*(\[[^\]]*\]|"[^"]*"|'[^']*'|[^\]\}\r\n]+)`)
	sensitiveLogCookieRegexp           = regexp.MustCompile(`(?i)\b(?:set-)?cookie\b\s*=\s*(\[[^\]]*\]|"[^"]*"|'[^']*'|[^,;\]\}\r\n]+)`)
	sensitiveLogSpaceKeyValueRegexp    = regexp.MustCompile(`(?i)(?:^|[\s,])\bpassword\b\s*[:=]\s*(\[[^\]]*\]|"[^"]*"|'[^']*'|[^\s,\]\}]+)`)
	sensitiveLogKeyValueRegexp         = regexp.MustCompile(`(?i)\b(?:(?:x-api-|api_?)key|(?:x-emby-|access_|refresh_|auth_|csrf_|x-csrf-|security)?token|password|accesskeysecrett?)\b\s*[:=]\s*(\[[^\]]*\]|"[^"]*"|'[^']*'|[^&\s,;\]\}]+)`)
	sensitiveLogPercentAuthRegexp      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_]|%[0-9a-f]{2})(?:x-emby-)?authorization\b(?:%20|\s)*(?:%3d|%3a)(?:%20|\s)*(?:(?:Bearer|Basic|Token)(?:%20|\s)+)?("[^"]*"|'[^']*'|[^\s&;"'%]+(?:%(?:0[^ad\s&;"'%]|2[^06\s&;"'%]|3[^b\s&;"'%]|[^023\s&;"'%])[^\s&;"'%]*)*|(?:%(?:0[^ad\s&;"'%]|2[^06\s&;"'%]|3[^b\s&;"'%]|[^023\s&;"'%])[^\s&;"'%]*)+)`)
	sensitiveLogPercentKeyValueRegexp  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_]|%[0-9a-f]{2})(?:(?:x-api-|api_?)key|(?:x-emby-|access_|refresh_|auth_|csrf_|x-csrf-|security)?token|password|accesskeysecrett?|(?:set-)?cookie)\b(?:%20|\s)*(?:%3d|%3a)(?:%20|\s)*("[^"]*"|'[^']*'|[^\s&;"'%]+(?:%(?:0[^ad\s&;"'%]|2[^06\s&;"'%]|3[^b\s&;"'%]|[^023\s&;"'%])[^\s&;"'%]*)*|(?:%(?:0[^ad\s&;"'%]|2[^06\s&;"'%]|3[^b\s&;"'%]|[^023\s&;"'%])[^\s&;"'%]*)+)`)
	sensitiveLogTelegramBotRegexp      = regexp.MustCompile(`(?i)(?:/|\b)(bot\d+:[A-Za-z0-9_-]{20,})`)
	logURLPattern                      = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	sensitiveLogURLUserinfoRegexp      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s"'<>?#]*@`)
	logJSONKeyRegexp                   = regexp.MustCompile(`(?:^|[{,])\s*"(?:\\.|[^"\\])*"\s*:`)
	logJSONStringRegexp                = regexp.MustCompile(`"(?:\\.|[^"\\])*"(?:\s*:)?`)
)

type sensitiveLogHints uint8

const (
	hintAuth sensitiveLogHints = 1 << iota
	hintCookie
	hintPassword
	hintOtherKey
	hintBot
	hintURLUserinfo
)

// RedactSensitiveLog 脱敏常见凭据字段；已知密钥也可用于清理路径或上游原文中的回显。
func RedactSensitiveLog(input string, secrets ...string) string {
	if input == "" {
		return input
	}
	hints := scanSensitiveLogHints(input)
	if len(secrets) == 0 && hints == 0 {
		return input
	}
	if len(secrets) > 0 {
		isJSON := json.Valid([]byte(input))
		for _, secret := range secrets {
			// 短口令只按明确字段处理，避免替换普通数字或 data/token 等键名。
			if utf8.RuneCountInString(secret) < 6 {
				continue
			}
			if !isJSON {
				input = replaceLogSecret(input, secret, isJSON)
			}
			quoted, _ := json.Marshal(secret) // string 的 JSON 编码不会失败。
			input = replaceLogSecret(input, string(quoted[1:len(quoted)-1]), isJSON)
			var unescaped bytes.Buffer
			encoder := json.NewEncoder(&unescaped)
			encoder.SetEscapeHTML(false)
			_ = encoder.Encode(secret)
			encoded := unescaped.Bytes()
			input = replaceLogSecret(input, string(encoded[1:len(encoded)-2]), isJSON)
		}
	}
	if hints == 0 {
		return input
	}
	output := input
	hasColon := strings.IndexByte(output, ':') >= 0
	hasEqual := strings.IndexByte(output, '=') >= 0
	hasColonOrEqual := hasColon || hasEqual
	hasQuote := strings.IndexByte(output, '"') >= 0 || strings.IndexByte(output, '\'') >= 0
	hasPercent := strings.IndexByte(output, '%') >= 0

	hasAuth := hints&hintAuth != 0
	hasCookie := hints&hintCookie != 0
	hasPassword := hints&hintPassword != 0
	hasOtherKey := hints&hintOtherKey != 0
	hasKVKey := hasAuth || hasCookie || hasPassword || hasOtherKey

	if hasKVKey && hasColon && hasQuote {
		output = redactLogQuotedValue(output)
	}
	if hasAuth && hasColonOrEqual {
		if strings.IndexByte(output, '"') >= 0 {
			output = redactLogValue(sensitiveLogMediaBrowserAuthRegexp, output)
		}
		output = redactLogValue(sensitiveLogAuthRegexp, output)
	}
	if hasCookie {
		if hasColon {
			output = redactLogValue(sensitiveLogCookieHeaderRegexp, output)
		}
		if hasEqual {
			output = redactLogValue(sensitiveLogCookieRegexp, output)
		}
	}
	if hasPassword && hasColonOrEqual {
		output = redactLogValue(sensitiveLogSpaceKeyValueRegexp, output)
	}
	if (hasPassword || hasOtherKey) && hasColonOrEqual {
		output = redactLogValue(sensitiveLogKeyValueRegexp, output)
	}
	if hasPercent {
		if hasAuth {
			output = redactLogValue(sensitiveLogPercentAuthRegexp, output)
		}
		if hasCookie || hasPassword || hasOtherKey {
			output = redactLogValue(sensitiveLogPercentKeyValueRegexp, output)
		}
	}
	if hints&hintBot != 0 && hasColon {
		output = redactLogValue(sensitiveLogTelegramBotRegexp, output)
	}
	if hints&hintURLUserinfo != 0 {
		output = sensitiveLogURLUserinfoRegexp.ReplaceAllString(output, "${1}"+redactedLogValue+"@")
	}
	return output
}

func scanSensitiveLogHints(input string) sensitiveLogHints {
	var hints sensitiveLogHints
	hasSchemeSep := false
	for i := 0; i < len(input); i++ {
		switch input[i] {
		case 'a', 'A':
			if hints&hintAuth == 0 && hasASCIIPrefixFold(input[i:], "authorization") {
				hints |= hintAuth
			} else if hints&hintOtherKey == 0 && (hasASCIIPrefixFold(input[i:], "api_key") ||
				hasASCIIPrefixFold(input[i:], "apikey") ||
				hasASCIIPrefixFold(input[i:], "api-key") ||
				hasASCIIPrefixFold(input[i:], "accesskeysecret")) {
				hints |= hintOtherKey
			}
		case 'p', 'P':
			if hints&hintPassword == 0 && hasASCIIPrefixFold(input[i:], "password") {
				hints |= hintPassword
			}
		case 't', 'T':
			if hints&hintOtherKey == 0 && hasASCIIPrefixFold(input[i:], "token") {
				hints |= hintOtherKey
			}
		case 'c', 'C':
			if hints&hintCookie == 0 && hasASCIIPrefixFold(input[i:], "cookie") {
				hints |= hintCookie
			}
		case 'b', 'B':
			if hints&hintBot == 0 && hasASCIIPrefixFold(input[i:], "bot") {
				hints |= hintBot
			}
		case ':':
			if !hasSchemeSep && i+2 < len(input) && input[i+1] == '/' && input[i+2] == '/' {
				hasSchemeSep = true
			}
		case '@':
			if hasSchemeSep {
				hints |= hintURLUserinfo
			}
		case 0xC5:
			// U+017F (ſ) 在正则 (?i) 中可折叠匹配 s，回退完整扫描避免遗漏。
			if i+1 < len(input) && input[i+1] == 0xBF {
				return scanSensitiveLogHintsSlow(input)
			}
		case 0xE2:
			// U+212A (K) 在正则 (?i) 中可折叠匹配 k，回退完整扫描避免遗漏。
			if i+2 < len(input) && input[i+1] == 0x84 && input[i+2] == 0xAA {
				return scanSensitiveLogHintsSlow(input)
			}
		}
	}
	return hints
}

func scanSensitiveLogHintsSlow(input string) sensitiveLogHints {
	lower := strings.ToLower(input)
	var hints sensitiveLogHints
	hasLongS := strings.Contains(lower, "ſ")
	if strings.Contains(lower, "authorization") {
		hints |= hintAuth
	}
	if strings.Contains(lower, "cookie") {
		hints |= hintCookie
	}
	if hasLongS || strings.Contains(lower, "password") {
		hints |= hintPassword
	}
	if hasLongS || strings.Contains(lower, "token") || strings.Contains(lower, "api_key") ||
		strings.Contains(lower, "apikey") || strings.Contains(lower, "api-key") ||
		strings.Contains(lower, "accesskeysecret") {
		hints |= hintOtherKey
	}
	if strings.Contains(lower, "bot") {
		hints |= hintBot
	}
	if idx := strings.Index(lower, "://"); idx >= 0 && strings.IndexByte(lower[idx+3:], '@') >= 0 {
		hints |= hintURLUserinfo
	}
	return hints
}

func hasASCIIPrefixFold(s, lowerASCII string) bool {
	if len(s) < len(lowerASCII) {
		return false
	}
	for i := range len(lowerASCII) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

func replaceLogSecret(input, secret string, isJSON bool) string {
	if !strings.Contains(input, secret) {
		return input
	}
	if isJSON {
		// 只替换字符串值，保留同值业务数字、空值、键名和原始 JSON 表示。
		return logJSONStringRegexp.ReplaceAllStringFunc(input, func(value string) string {
			if strings.HasSuffix(value, ":") || !strings.Contains(value, secret) {
				return value
			}
			var output strings.Builder
			output.WriteByte('"')
			for i := 1; i < len(value)-1; {
				if strings.HasPrefix(value[i:], secret) {
					output.WriteString(redactedLogValue)
					i += len(secret)
					continue
				}
				size := 1
				// 有效 JSON 的转义作为整体跳过，不能从反斜杠或 Unicode 转义中间匹配。
				if value[i] == '\\' {
					size = 2
					if value[i+1] == 'u' {
						size = 6
					}
				}
				output.WriteString(value[i : i+size])
				i += size
			}
			output.WriteByte('"')
			return output.String()
		})
	}
	// 保留 JSON 键的原文本，不解包正文或改写未知字段与数值。
	var output strings.Builder
	start := 0
	for _, key := range logJSONKeyRegexp.FindAllStringIndex(input, -1) {
		output.WriteString(strings.ReplaceAll(input[start:key[0]], secret, redactedLogValue))
		output.WriteString(input[key[0]:key[1]])
		start = key[1]
	}
	output.WriteString(strings.ReplaceAll(input[start:], secret, redactedLogValue))
	return output.String()
}

func redactLogQuotedValue(input string) string {
	var output strings.Builder
	position := 0
	for {
		loc := sensitiveLogQuotedRegexp.FindStringIndex(input[position:])
		if loc == nil {
			if position == 0 {
				return input
			}
			output.WriteString(input[position:])
			return output.String()
		}
		matchStart := position + loc[0]
		matchEnd := position + loc[1]
		colonOffset := strings.IndexByte(input[matchStart:matchEnd], ':')
		if colonOffset < 0 {
			if position == 0 {
				output.Grow(len(input))
			}
			output.WriteString(input[position:matchEnd])
			position = matchEnd
			continue
		}
		start := matchStart + colonOffset + 1
		for start < matchEnd && (input[start] == ' ' || input[start] == '\t' || input[start] == '\n' || input[start] == '\r' || input[start] == '\f' || input[start] == '\v') {
			start++
		}
		end := matchEnd
		if position == 0 {
			output.Grow(len(input))
		}
		value := input[start:end]
		output.WriteString(input[position:start])
		if value == "" || value == `""` || value == "''" || value == "null" {
			output.WriteString(value)
			position = end
			continue
		}
		if prefix := quotedRedactedLogPrefix(input, start, value); prefix != 0 {
			output.WriteString(value[:prefix])
			position = start + prefix
			continue
		}
		mask := redactedLogValue
		if (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			mask = string(value[0]) + mask + string(value[0])
		}
		output.WriteString(mask)
		position = end
	}
}

func redactLogValue(pattern *regexp.Regexp, input string) string {
	var output strings.Builder
	position := 0
	for {
		loc := pattern.FindStringIndex(input[position:])
		if loc == nil {
			if position == 0 {
				return input
			}
			output.WriteString(input[position:])
			return output.String()
		}
		matchStart := position + loc[0]
		matchEnd := position + loc[1]
		indices := pattern.FindStringSubmatchIndex(input[matchStart:matchEnd])
		if len(indices) < 4 || indices[2] < 0 {
			if position == 0 {
				output.Grow(len(input))
			}
			output.WriteString(input[position:matchEnd])
			position = matchEnd
			continue
		}
		start, end := matchStart+indices[2], matchStart+indices[3]
		if position == 0 {
			output.Grow(len(input))
		}
		value := input[start:end]
		output.WriteString(input[position:start])
		if value == "" || value == `""` || value == "''" || value == "null" {
			output.WriteString(value)
			position = end
			continue
		}
		if prefix := quotedRedactedLogPrefix(input, start, value); prefix != 0 {
			// 只消费已掩码前缀，后缀仍要检查，不能放过其中的其他凭据。
			output.WriteString(value[:prefix])
			position = start + prefix
			continue
		}
		mask := redactedLogValue
		if (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			mask = string(value[0]) + mask + string(value[0])
		}
		output.WriteString(mask)
		position = end
	}
}

func quotedRedactedLogPrefix(input string, start int, value string) int {
	for _, mask := range []string{redactedLogValue, `\"` + redactedLogValue + `\"`} {
		suffix, ok := strings.CutPrefix(value, mask)
		if !ok {
			continue
		}
		boundary := suffix == "" || suffix[0] == '"' || suffix[0] == '\'' ||
			strings.HasPrefix(suffix, `\n`) || strings.HasPrefix(suffix, `\r`) ||
			strings.HasPrefix(suffix, `\t`) || strings.HasPrefix(suffix, `\"`)
		if boundary {
			// 必须处于完整引用文本内部；原凭据中的字面量 \n 不是格式边界。
			for _, quoted := range logJSONStringRegexp.FindAllStringIndex(input, -1) {
				if quoted[0] < start && start < quoted[1]-1 {
					return len(mask)
				}
			}
		}
	}
	return 0
}

// SafeLogText 返回安全的普通日志原因，保留 URL 来源并清理已知凭据。
func SafeLogText(input string, secrets ...string) string {
	detail := RedactSensitiveLog(input, secrets...)
	return logURLPattern.ReplaceAllStringFunc(detail, func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" {
			return "<url>"
		}
		return parsed.Scheme + "://" + parsed.Host
	})
}

type logSecretsError struct {
	error
	secrets []string
}

func (e *logSecretsError) Unwrap() error { return e.error }

// WithLogSecrets 为原错误附上本次请求的日志凭据副本，保留文本和错误链。
func WithLogSecrets(err error, secrets ...string) error {
	if err == nil || len(secrets) == 0 {
		return err
	}
	return &logSecretsError{error: err, secrets: append([]string(nil), secrets...)}
}

// SafeLogError 累计错误链中的请求凭据后生成安全原因，不受 unsafe 开关影响。
func SafeLogError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	known := append([]string(nil), secrets...)
	var collect func(error)
	collect = func(cause error) {
		if cause == nil {
			return
		}
		if wrapped, ok := cause.(*logSecretsError); ok {
			known = append(known, wrapped.secrets...)
		}
		switch wrapped := cause.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range wrapped.Unwrap() {
				collect(child)
			}
		case interface{ Unwrap() error }:
			collect(wrapped.Unwrap())
		}
	}
	collect(err)
	return SafeLogText(err.Error(), known...)
}

// UnsafeSensitiveLogEnabled 判断是否允许 unsafe 敏感调试日志输出完整值。
func UnsafeSensitiveLogEnabled() bool {
	value := strings.TrimSpace(os.Getenv(UnsafeSensitiveLogEnv))
	return value == "1" || strings.EqualFold(value, "true") || strings.EqualFold(value, "yes")
}
