// Package limited provides DynamoDB-based rate limiting
package limited

import (
	"context"
	"time"
)

// RateLimiter defines the interface for rate limiting implementations
type RateLimiter interface {
	// CheckLimit checks if a request is allowed based on rate limits
	CheckLimit(ctx context.Context, key RateLimitKey) (*LimitDecision, error)

	// RecordRequest records that a request was made (should be called after CheckLimit)
	RecordRequest(ctx context.Context, key RateLimitKey) error

	// GetUsage returns current usage statistics for a rate limit key
	GetUsage(ctx context.Context, key RateLimitKey) (*UsageStats, error)
}

// AtomicRateLimiter extends RateLimiter with atomic check-and-increment support
type AtomicRateLimiter interface {
	RateLimiter
	// CheckAndIncrement performs an atomic check and increment operation
	// Returns the new count and whether the request is allowed
	CheckAndIncrement(ctx context.Context, key RateLimitKey) (*LimitDecision, error)
}

// RateLimitKey identifies a unique rate limit bucket
type RateLimitKey struct {
	// Identifier is the primary identifier for the rate limit (e.g., partner_id, user_id, api_key)
	Identifier string
	// Resource identifies what resource is being accessed (e.g., "api/v1/users", "oauth/token")
	Resource string
	// Operation identifies the operation being performed (e.g., "GET", "POST", "READ", "WRITE")
	Operation string
	// Metadata provides additional context for the rate limit check
	Metadata map[string]string
}

// LimitDecision represents the result of a rate limit check
type LimitDecision struct {
	// Allowed indicates whether the request is allowed
	Allowed bool
	// CurrentCount is the current number of requests in the window
	CurrentCount int
	// Limit is the maximum allowed requests
	Limit int
	// ResetsAt is when the current window resets
	ResetsAt time.Time
	// RetryAfter is set if request is not allowed, indicating when to retry
	RetryAfter *time.Duration
}

// UsageStats provides detailed usage information
type UsageStats struct {
	Identifier    string
	Resource      string
	CurrentHour   UsageWindow
	CurrentMinute UsageWindow
	DailyTotal    int
	CustomWindows map[string]UsageWindow // For custom window sizes
}

// UsageWindow represents usage within a time window
type UsageWindow struct {
	Count       int
	Limit       int
	WindowStart time.Time
	WindowEnd   time.Time
}

// RateLimitStrategy defines how rate limits are calculated
type RateLimitStrategy interface {
	// CalculateWindows returns the time windows to check for the current time
	CalculateWindows(now time.Time) []TimeWindow

	// GetLimit returns the limit for a given key
	GetLimit(key RateLimitKey) int

	// ShouldAllow determines if a request should be allowed given current counts
	ShouldAllow(counts map[string]int, limit int) bool
}

// TimeWindow represents a time period for rate limiting
type TimeWindow struct {
	Start time.Time
	End   time.Time
	Key   string // Used for storage key generation
}

// Config contains configuration for the rate limiter
type Config struct {
	// Default limits
	DefaultRequestsPerHour   int
	DefaultRequestsPerMinute int
	DefaultBurstCapacity     int

	// Feature flags
	EnableBurstCapacity bool
	EnableSoftLimits    bool // Warn but don't block
	FailOpen            bool // Allow requests if rate limiter fails

	// Storage settings
	TableName      string
	ConsistentRead bool
	TTLHours       int

	// Custom limits by identifier
	IdentifierLimits map[string]Limit

	// Custom limits by resource
	ResourceLimits map[string]Limit
}

// Limit defines rate limits for a specific entity
type Limit struct {
	RequestsPerHour   int
	RequestsPerMinute int
	BurstCapacity     int
	CustomWindows     map[string]WindowLimit // e.g., "5m": {Requests: 100}
}

// WindowLimit defines limits for a custom time window
type WindowLimit struct {
	Duration time.Duration
	Requests int
}

// Clock interface for time operations (allows mocking in tests)
type Clock interface {
	Now() time.Time
}

// RealClock implements Clock using actual time
type RealClock struct{}

// Now returns the current time
func (RealClock) Now() time.Time {
	return time.Now()
}

// Error types for rate limiting
type ErrorType string

const (
	ErrorTypeInternal     ErrorType = "internal_error"
	ErrorTypeRateLimit    ErrorType = "rate_limit_exceeded"
	ErrorTypeInvalidInput ErrorType = "invalid_input"
)

// Error represents a rate limiter error
type Error struct {
	Type    ErrorType
	Message string
	Cause   error
}

// Error implements the error interface
func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Message + ": " + e.Cause.Error()
	}
	return e.Message
}

// Unwrap returns the underlying error
func (e *Error) Unwrap() error {
	return e.Cause
}

// NewError creates a new rate limiter error
func NewError(errorType ErrorType, message string) *Error {
	return &Error{
		Type:    errorType,
		Message: message,
	}
}

// WrapError wraps an error with additional context
func WrapError(cause error, errorType ErrorType, message string) *Error {
	return &Error{
		Type:    errorType,
		Message: message,
		Cause:   cause,
	}
}
