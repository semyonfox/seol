package app

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// expiryUnlimited marks "never expires". It is a distinct sentinel rather than
// zero so an unset configuration value can still fall back to a default.
const expiryUnlimited = time.Duration(-1)

// resolveExpiry turns a requested expiry into a TTL. An empty request keeps
// fallback, capped at the current maximum in case the operator lowered it.
func (s *Server) resolveExpiry(value string, fallback time.Duration) (time.Duration, error) {
	maxExpiry := s.cfg.MaxExpiry
	if strings.TrimSpace(value) == "" {
		if maxExpiry != expiryUnlimited && (fallback == expiryUnlimited || fallback > maxExpiry) {
			return maxExpiry, nil
		}
		return fallback, nil
	}
	ttl, err := parseExpiry(value)
	if err != nil || (ttl <= 0 && ttl != expiryUnlimited) {
		return 0, errors.New("use an expiry such as 1h, 1d, 7d, or never")
	}
	if maxExpiry != expiryUnlimited && (ttl == expiryUnlimited || ttl > maxExpiry) {
		return 0, fmt.Errorf("expiry must not exceed %s", formatExpiry(maxExpiry))
	}
	return ttl, nil
}

// expiresAt is the stored expiry for a TTL starting now: nil (SQL NULL) when
// the page never expires.
func expiresAt(ttl time.Duration, now time.Time) *string {
	if ttl == expiryUnlimited {
		return nil
	}
	value := now.UTC().Add(ttl).Format(time.RFC3339)
	return &value
}

// ttlSeconds stores an unlimited TTL as -1 so it round-trips through SQLite.
func ttlSeconds(d time.Duration) int64 {
	if d == expiryUnlimited {
		return -1
	}
	return int64(d / time.Second)
}

func ttlDuration(seconds int64) time.Duration {
	if seconds < 0 {
		return expiryUnlimited
	}
	return time.Duration(seconds) * time.Second
}

func parseExpiry(value string) (time.Duration, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "never" {
		return expiryUnlimited, nil
	}
	if days, ok := strings.CutSuffix(value, "d"); ok {
		hours, err := time.ParseDuration(days + "h")
		if err != nil {
			return 0, err
		}
		if hours > math.MaxInt64/24 || hours < math.MinInt64/24 {
			return 0, errors.New("expiry is too long")
		}
		return hours * 24, nil
	}
	return time.ParseDuration(value)
}

func formatExpiry(d time.Duration) string {
	if d == expiryUnlimited {
		return "never"
	}
	if d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
	return d.String()
}
