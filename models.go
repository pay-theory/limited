// Package limited provides DynamoDB-based rate limiting
package limited

import (
	"fmt"
	"os"
	"time"
)

// RateLimitEntry tracks rate limit usage in DynamoDB
type RateLimitEntry struct {
	// PK/SK pattern for composite keys
	PK         string `dynamorm:"pk" json:"pk"` // {identifier}#{window_start}
	SK         string `dynamorm:"sk" json:"sk"` // {resource}#{operation}
	Identifier string `json:"identifier"`       // e.g., partner_id, user_id
	Resource   string `json:"resource"`         // e.g., "api/v1/users"
	Operation  string `json:"operation"`        // e.g., "GET", "POST"

	// Window information
	WindowStart int64  `json:"window_start"` // Unix timestamp
	WindowType  string `json:"window_type"`  // "MINUTE", "HOUR", "CUSTOM"
	WindowID    string `json:"window_id"`    // For query purposes

	// Rate limit tracking
	Count int64 `json:"count"` // Counter (atomic via UpdateBuilder)

	// TTL for automatic cleanup
	TTL int64 `dynamorm:"ttl" json:"ttl"` // Unix timestamp for expiration

	// Metadata
	CreatedAt time.Time         `dynamorm:"created_at" json:"created_at"`
	UpdatedAt time.Time         `dynamorm:"updated_at" json:"updated_at"`
	Metadata  map[string]string `json:"metadata,omitempty"` // Additional context
}

// SetKeys sets the PK and SK based on identifier, window_start, resource and operation
func (r *RateLimitEntry) SetKeys() {
	r.PK = fmt.Sprintf("%s#%d", r.Identifier, r.WindowStart)
	r.SK = fmt.Sprintf("%s#%s", r.Resource, r.Operation)
}

// GetCompositeID returns a unique identifier for the rate limit entry
func (r *RateLimitEntry) GetCompositeID() string {
	return fmt.Sprintf("%s#%d#%s#%s", r.Identifier, r.WindowStart, r.Resource, r.Operation)
}

// SetTTL sets the TTL based on window duration and buffer time
func (r *RateLimitEntry) SetTTL(windowDuration time.Duration, bufferDuration time.Duration) {
	// TTL is window start + window duration + buffer
	r.TTL = r.WindowStart + int64(windowDuration.Seconds()) + int64(bufferDuration.Seconds())
}

// TableName returns the table name for RateLimitEntry
// Can be overridden by setting LIMITED_TABLE_NAME environment variable
func (RateLimitEntry) TableName() string {
	tableName := os.Getenv("LIMITED_TABLE_NAME")
	if tableName == "" {
		return "rate-limits"
	}
	return tableName
}

// RateLimitWindow represents a time window for rate limiting
type RateLimitWindow struct {
	WindowType string // "MINUTE", "HOUR", "CUSTOM_<duration>"
	Start      time.Time
	End        time.Time
}

// GetMinuteWindow returns the current minute window
func GetMinuteWindow(now time.Time) RateLimitWindow {
	// Round down to the start of the current minute
	start := now.Truncate(time.Minute)
	end := start.Add(time.Minute)

	return RateLimitWindow{
		WindowType: "MINUTE",
		Start:      start,
		End:        end,
	}
}

// GetHourWindow returns the current hour window
func GetHourWindow(now time.Time) RateLimitWindow {
	// Round down to the start of the current hour
	start := now.Truncate(time.Hour)
	end := start.Add(time.Hour)

	return RateLimitWindow{
		WindowType: "HOUR",
		Start:      start,
		End:        end,
	}
}

// GetFixedWindow returns a fixed time window
func GetFixedWindow(now time.Time, duration time.Duration) RateLimitWindow {
	// Round down to the nearest window boundary
	windowNanos := duration.Nanoseconds()
	nowNanos := now.UnixNano()
	startNanos := (nowNanos / windowNanos) * windowNanos

	start := time.Unix(0, startNanos)
	end := start.Add(duration)

	return RateLimitWindow{
		WindowType: fmt.Sprintf("CUSTOM_%s", duration.String()),
		Start:      start,
		End:        end,
	}
}

// GetDayWindow returns the current day window
func GetDayWindow(now time.Time) RateLimitWindow {
	// Round down to the start of the current day (midnight)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	end := start.AddDate(0, 0, 1)

	return RateLimitWindow{
		WindowType: "DAY",
		Start:      start,
		End:        end,
	}
}
