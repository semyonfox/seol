package app

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// control characters in a server response can be interpreted by the terminal
func printable(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, value)
}

func displayTitle(title string) string {
	if title == "" {
		return "-"
	}
	return printable(title)
}

func printPage(p page) {
	fmt.Printf("%-22s  %-8s  %-10s  %-20s  %s\n", p.ID, printable(p.Status), expiryDisplay(p.ExpiresAt), displayTitle(p.Title), printable(p.URL))
}

func formatStats(result stats) string {
	nearest := "none"
	if result.NearestExpiry != nil {
		nearest = expiryDisplay(result.NearestExpiry)
	}
	return fmt.Sprintf("Active pages:   %d\nExpired pages:  %d\nDeleted pages:  %d\nStored content: %s across %d files\nNearest expiry: %s\n",
		result.ActivePages, result.ExpiredPages, result.DeletedPages, formatBytes(result.StoredBytes), result.StoredFiles, nearest)
}

func formatBytes(value int64) string {
	const unit = int64(1024)
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	divisor, suffix := unit, "KiB"
	for _, next := range []string{"MiB", "GiB", "TiB"} {
		if value < divisor*unit {
			break
		}
		divisor *= unit
		suffix = next
	}
	return fmt.Sprintf("%.1f %s", float64(value)/float64(divisor), suffix)
}

func expiryDisplay(value *string) string {
	if value == nil {
		return "never"
	}
	expires, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return printable(*value)
	}
	remaining := time.Until(expires)
	if remaining <= 0 {
		return "expired"
	}
	if remaining >= 24*time.Hour {
		return fmt.Sprintf("%dd%dh", int(remaining/(24*time.Hour)), int((remaining%(24*time.Hour))/time.Hour))
	}
	if remaining >= time.Hour {
		return fmt.Sprintf("%dh%dm", int(remaining/time.Hour), int((remaining%time.Hour)/time.Minute))
	}
	return fmt.Sprintf("%dm", max(1, int(remaining/time.Minute)))
}
