// Package netfx implements optional network-effect simulation middleware:
// per-request delay (fixed or random range), failure injection (probabilistic
// 5xx or header-forced status), and bandwidth throttling. It is intended to
// help an AI-driven test harness validate that user-uploaded JS handles slow
// networks, transient errors, and partial responses.
package netfx

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Config controls the middleware. All zero values disable the corresponding
// effect, so the middleware is safe to mount with the zero Config.
type Config struct {
	Enabled       bool    `yaml:"enabled"`
	Delay         string  `yaml:"delay"`          // "100ms" or "10ms:500ms" (random in range)
	FailRate      float64 `yaml:"fail_rate"`      // 0.0..1.0 — probability of forced failure
	FailStatus    int     `yaml:"fail_status"`    // status used for injected failures (default 500)
	BandwidthKBps int     `yaml:"bandwidth_kbps"` // 0 = unlimited
	AllowHeaders  bool    `yaml:"allow_headers"`  // honor X-Mock-* request headers
}

// Request headers a client can set to control behavior when AllowHeaders=true.
const (
	HeaderDelay     = "X-Mock-Delay"     // e.g. "1s" or "100ms:2s"
	HeaderStatus    = "X-Mock-Status"    // force this status (overrides handler)
	HeaderFail      = "X-Mock-Fail"      // any non-empty value forces a fail
	HeaderBandwidth = "X-Mock-Bandwidth" // kilobytes/sec for the response body
	HeaderInjected  = "X-Mock-Injected"  // response marker for synthetic responses
)

// Middleware returns an HTTP middleware applying the configured effects. When
// cfg.Enabled is false, it returns a pass-through.
func Middleware(cfg Config) func(http.Handler) http.Handler {
	if !cfg.Enabled {
		return func(next http.Handler) http.Handler { return next }
	}
	if cfg.FailStatus == 0 {
		cfg.FailStatus = http.StatusInternalServerError
	}
	defLow, defHigh, _ := parseDelay(cfg.Delay)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 1. Delay
			low, high := defLow, defHigh
			if cfg.AllowHeaders {
				if h := r.Header.Get(HeaderDelay); h != "" {
					if l, hi, ok := parseDelay(h); ok {
						low, high = l, hi
					}
				}
			}
			if d := pickDelay(low, high); d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}

			// 2. Forced status / probabilistic failure
			forced := 0
			if cfg.AllowHeaders {
				if h := r.Header.Get(HeaderStatus); h != "" {
					if n, err := strconv.Atoi(h); err == nil && n >= 100 && n < 600 {
						forced = n
					}
				}
				if forced == 0 && r.Header.Get(HeaderFail) != "" {
					forced = cfg.FailStatus
				}
			}
			if forced == 0 && cfg.FailRate > 0 && rand.Float64() < cfg.FailRate {
				forced = cfg.FailStatus
			}
			if forced != 0 {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set(HeaderInjected, "true")
				w.WriteHeader(forced)
				fmt.Fprintf(w, `{"error":"injected by netfx","status":%d}`, forced)
				return
			}

			// 3. Bandwidth throttle
			kbps := cfg.BandwidthKBps
			if cfg.AllowHeaders {
				if h := r.Header.Get(HeaderBandwidth); h != "" {
					if n, err := strconv.Atoi(h); err == nil && n > 0 {
						kbps = n
					}
				}
			}
			if kbps > 0 {
				next.ServeHTTP(&throttledWriter{ResponseWriter: w, bytesPerSec: kbps * 1024}, r)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// parseDelay accepts "100ms" or "10ms:500ms" (low:high) and returns the bounds.
func parseDelay(s string) (low, high time.Duration, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, false
	}
	if i := strings.Index(s, ":"); i > 0 {
		lo, err1 := time.ParseDuration(strings.TrimSpace(s[:i]))
		hi, err2 := time.ParseDuration(strings.TrimSpace(s[i+1:]))
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		if lo > hi {
			lo, hi = hi, lo
		}
		return lo, hi, true
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, 0, false
	}
	return d, d, true
}

func pickDelay(low, high time.Duration) time.Duration {
	if high <= 0 {
		return 0
	}
	if low == high {
		return low
	}
	span := int64(high - low)
	if span <= 0 {
		return low
	}
	return low + time.Duration(rand.Int64N(span))
}

// throttledWriter limits body throughput to bytesPerSec by sleeping between
// fixed-size chunks. It flushes after each chunk so bytes actually leave.
type throttledWriter struct {
	http.ResponseWriter
	bytesPerSec int
}

const throttleChunk = 4096

func (w *throttledWriter) Write(p []byte) (int, error) {
	if w.bytesPerSec <= 0 {
		return w.ResponseWriter.Write(p)
	}
	total := 0
	for len(p) > 0 {
		n := throttleChunk
		if n > len(p) {
			n = len(p)
		}
		nn, err := w.ResponseWriter.Write(p[:n])
		total += nn
		if err != nil {
			return total, err
		}
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(time.Duration(float64(time.Second) * float64(nn) / float64(w.bytesPerSec)))
		p = p[n:]
	}
	return total, nil
}

// Flush delegates so chunk flushes work when this writer is wrapped by another.
func (w *throttledWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
