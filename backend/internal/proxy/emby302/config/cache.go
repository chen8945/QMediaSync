package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// durationMap 将字符串时间单位映射为 time.Duration
var durationMap = map[string]time.Duration{
	"d": time.Hour * 24,
	"h": time.Hour,
	"m": time.Minute,
	"s": time.Second,
}

type Cache struct {
	Enable  bool          `yaml:"enable"`  // 是否启用缓存
	Expired string        `yaml:"expired"` // 缓存过期时间
	expired time.Duration // 配置初始化后转换出的标准时间对象
}

func (c *Cache) ExpiredDuration() time.Duration {
	return c.expired
}

// ParseCacheDuration 解析缓存过期时间字符串（空值默认 24 小时，支持 s/m/h/d）。
func ParseCacheDuration(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 {
		return time.Hour * 24, nil
	}
	timeFlag := trimmed[len(trimmed)-1:]
	duration, ok := durationMap[timeFlag]
	if !ok {
		return 0, fmt.Errorf("cache.expired 配置错误: %s, 支持的时间单位: s, m, h, d", timeFlag)
	}
	base, err := strconv.Atoi(trimmed[:len(trimmed)-1])
	if err != nil {
		return 0, fmt.Errorf("cache.expired 配置错误: %v", err)
	}
	if base < 1 {
		return 0, fmt.Errorf("cache.expired 配置错误: %d, 值需大于 0", base)
	}
	return time.Duration(base) * duration, nil
}

func (c *Cache) Init() error {
	expired, err := ParseCacheDuration(c.Expired)
	if err != nil {
		return err
	}
	c.expired = expired
	return nil
}
