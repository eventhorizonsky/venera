package jobs

import (
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// RetryPolicy 描述退避重试策略。Delay 使用指数退避：
//
//	delay(n) = min(Max, Base * 2^(n-1))
//
// NextDelay 在 Delay 基础上叠加 ±Jitter 的抖动，避免大量任务在同一时刻
// 一起重试（thundering herd）。MaxAttempts=0 表示临时故障无限重试——
// 只要错误仍是临时的（网络、限流、上游 5xx），任务就会一直被保留到完成。
type RetryPolicy struct {
	Base        time.Duration
	Max         time.Duration
	MaxAttempts int
	Jitter      float64
}

// DefaultRetryPolicy 默认 2s 起步、指数增长、封顶 30 分钟、无限重试。
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{Base: 2 * time.Second, Max: 30 * time.Minute, MaxAttempts: 0, Jitter: 0.2}
}

func (p RetryPolicy) normalized() RetryPolicy {
	if p.Base <= 0 {
		p.Base = 2 * time.Second
	}
	if p.Max <= 0 {
		p.Max = 30 * time.Minute
	}
	if p.Max < p.Base {
		p.Max = p.Base
	}
	if p.Jitter < 0 {
		p.Jitter = 0
	}
	if p.Jitter > 0.5 {
		p.Jitter = 0.5
	}
	return p
}

// Delay 返回第 attempt 次失败后的确定性退避时长（attempt 从 1 开始）。
func (p RetryPolicy) Delay(attempt int) time.Duration {
	p = p.normalized()
	if attempt < 1 {
		attempt = 1
	}
	d := p.Base
	for i := 1; i < attempt; i++ {
		if d >= p.Max/2 {
			d = p.Max
			break
		}
		d *= 2
	}
	if d > p.Max {
		d = p.Max
	}
	return d
}

// NextDelay 返回带随机抖动的退避时长（[1-Jitter, 1+Jitter] 倍，封顶 Max）。
func (p RetryPolicy) NextDelay(attempt int) time.Duration {
	p = p.normalized()
	d := p.Delay(attempt)
	if p.Jitter <= 0 {
		return d
	}
	factor := 1 + (rand.Float64()*2-1)*p.Jitter
	out := time.Duration(float64(d) * factor)
	if out < 0 {
		out = 0
	}
	if out > p.Max {
		out = p.Max
	}
	return out
}

// Settings 是可在管理面板运行时调整的下载引擎参数。
type Settings struct {
	// MaxAttempts 是临时故障的最大重试次数；0 = 不设上限，自动重试直到完成。
	MaxAttempts int `json:"maxAttempts"`
	// RetryBaseSeconds / RetryMaxSeconds 是退避的起点与封顶。
	RetryBaseSeconds int `json:"retryBaseSeconds"`
	RetryMaxSeconds  int `json:"retryMaxSeconds"`
	// DownloadConcurrency 是单章内图片并发数（热更新）。
	DownloadConcurrency int `json:"downloadConcurrency"`
	// AutoDownloadFavorites 控制同步到收藏后是否自动入队。
	AutoDownloadFavorites bool `json:"autoDownloadFavorites"`
	// MaxLibraryBytes 是库大小软上限（0 = 不限）。超过后新任务会退避等待。
	MaxLibraryBytes int64 `json:"maxLibraryBytes"`
}

func DefaultSettings() Settings {
	return Settings{
		MaxAttempts:           0,
		RetryBaseSeconds:      2,
		RetryMaxSeconds:       1800,
		DownloadConcurrency:   6,
		AutoDownloadFavorites: true,
		MaxLibraryBytes:       0,
	}
}

// Normalize 把越界值拉回安全范围。
func (s Settings) Normalize() Settings {
	if s.MaxAttempts < 0 {
		s.MaxAttempts = 0
	}
	if s.RetryBaseSeconds < 1 {
		s.RetryBaseSeconds = 1
	}
	if s.RetryMaxSeconds < s.RetryBaseSeconds {
		s.RetryMaxSeconds = s.RetryBaseSeconds
	}
	if s.RetryMaxSeconds > 24*3600 {
		s.RetryMaxSeconds = 24 * 3600
	}
	if s.DownloadConcurrency < 1 {
		s.DownloadConcurrency = 1
	}
	if s.DownloadConcurrency > 32 {
		s.DownloadConcurrency = 32
	}
	if s.MaxLibraryBytes < 0 {
		s.MaxLibraryBytes = 0
	}
	return s
}

func (s Settings) Policy() RetryPolicy {
	p := DefaultRetryPolicy()
	s = s.Normalize()
	p.Base = time.Duration(s.RetryBaseSeconds) * time.Second
	p.Max = time.Duration(s.RetryMaxSeconds) * time.Second
	p.MaxAttempts = s.MaxAttempts
	return p
}

// SettingsStore 是并发安全的运行时设置容器，由 worker / downloader / API 共享。
type SettingsStore struct {
	mu sync.RWMutex
	s  Settings
}

func NewSettingsStore(s Settings) *SettingsStore {
	return &SettingsStore{s: s.Normalize()}
}

func (st *SettingsStore) Get() Settings {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.s
}

func (st *SettingsStore) Set(s Settings) Settings {
	s = s.Normalize()
	st.mu.Lock()
	st.s = s
	st.mu.Unlock()
	return s
}

// humanDuration 把退避时长格式化为中文可读文本。
func humanDuration(d time.Duration) string {
	if d < time.Second {
		return "立即"
	}
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%.1f 小时", d.Hours())
	}
	return fmt.Sprintf("%.1f 天", d.Hours()/24)
}
