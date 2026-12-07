package httpapi

import (
	"sync"
	"time"
)

// accessRateLimiter bounds public gateway work before authentication. Entries
// are pruned as their windows end so arbitrary client addresses cannot grow
// the map indefinitely.
type accessRateLimiter struct {
	mu                  sync.Mutex
	requests            map[string]rateWindow
	handoffs            map[string]rateWindow
	sessionCreates      map[string]rateWindow
	sessionCreateGlobal rateWindow
}

type rateWindow struct {
	start time.Time
	count int
}

func newAccessRateLimiter() *accessRateLimiter {
	return &accessRateLimiter{requests: make(map[string]rateWindow), handoffs: make(map[string]rateWindow), sessionCreates: make(map[string]rateWindow)}
}

func (l *accessRateLimiter) allowRequest(key string, now time.Time) bool {
	return l.allow(l.requests, key, now, 600)
}

func (l *accessRateLimiter) allowHandoff(key string, now time.Time) bool {
	return l.allow(l.handoffs, key, now, 120)
}

// Only new sessions consume this budget. Reopening an authorized Resource
// reuses its session without charging the creation rate.
func (l *accessRateLimiter) allowSessionCreate(userID, clientIP string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sessionCreates) >= 8192 {
		for key, window := range l.sessionCreates {
			if now.Sub(window.start) >= time.Minute {
				delete(l.sessionCreates, key)
			}
		}
		if len(l.sessionCreates) >= 8192 {
			return false
		}
	}
	userKey, ipKey := "u:"+userID, "ip:"+clientIP
	user := currentRateWindow(l.sessionCreates[userKey], now)
	ip := currentRateWindow(l.sessionCreates[ipKey], now)
	global := currentRateWindow(l.sessionCreateGlobal, now)
	if user.count >= 60 || ip.count >= 120 || global.count >= 512 {
		return false
	}
	user.count++
	ip.count++
	global.count++
	l.sessionCreates[userKey], l.sessionCreates[ipKey], l.sessionCreateGlobal = user, ip, global
	return true
}
func currentRateWindow(window rateWindow, now time.Time) rateWindow {
	if window.start.IsZero() || now.Sub(window.start) >= time.Minute {
		return rateWindow{start: now}
	}
	return window
}

func (l *accessRateLimiter) allow(windows map[string]rateWindow, key string, now time.Time, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if key == "" {
		key = "unknown"
	}
	window := windows[key]
	if window.start.IsZero() || now.Sub(window.start) >= time.Minute {
		window = rateWindow{start: now}
	}
	if _, known := windows[key]; !known && len(windows) >= 8192 {
		for candidate, value := range windows {
			if now.Sub(value.start) >= time.Minute {
				delete(windows, candidate)
			}
		}
		if len(windows) >= 8192 {
			return false
		}
	}
	if window.count >= limit {
		return false
	}
	window.count++
	windows[key] = window
	return true
}
