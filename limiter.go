// Package limited provides DynamoDB-based rate limiting
package limited

import (
	"context"
	"time"

	"github.com/pay-theory/dynamorm/pkg/core"
	dynamormErrors "github.com/pay-theory/dynamorm/pkg/errors"
	"go.uber.org/zap"
)

// DynamoRateLimiter implements RateLimiter using DynamoDB via DynamORM
type DynamoRateLimiter struct {
	db       core.DB
	config   *Config
	strategy RateLimitStrategy
	logger   *zap.Logger
	clock    Clock // For testing with frozen time
}

// NewDynamoRateLimiter creates a new DynamoDB-based rate limiter
func NewDynamoRateLimiter(db core.DB, config *Config, strategy RateLimitStrategy, logger *zap.Logger) *DynamoRateLimiter {
	if config == nil {
		config = DefaultConfig()
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	return &DynamoRateLimiter{
		db:       db,
		config:   config,
		strategy: strategy,
		logger:   logger,
		clock:    RealClock{},
	}
}

// DefaultConfig returns a default configuration
func DefaultConfig() *Config {
	return &Config{
		DefaultRequestsPerHour:   1000,
		DefaultRequestsPerMinute: 100,
		DefaultBurstCapacity:     10,
		EnableBurstCapacity:      false,
		EnableSoftLimits:         false,
		FailOpen:                 true,
		TableName:                "rate-limits",
		ConsistentRead:           false,
		TTLHours:                 1,
		IdentifierLimits:         make(map[string]Limit),
		ResourceLimits:           make(map[string]Limit),
	}
}

// CheckLimit checks if a request is allowed based on rate limits
func (r *DynamoRateLimiter) CheckLimit(ctx context.Context, key RateLimitKey) (*LimitDecision, error) {
	now := r.clock.Now()
	windows := r.strategy.CalculateWindows(now)

	// Query for all windows
	counts := make(map[string]int)
	for _, window := range windows {
		// Create an entry to query
		entry := &RateLimitEntry{
			Identifier:  key.Identifier,
			WindowStart: window.Start.Unix(),
			Resource:    key.Resource,
			Operation:   key.Operation,
		}
		entry.SetKeys()

		// Use DynamORM to get the record
		var record RateLimitEntry

		err := r.db.Model(&RateLimitEntry{}).
			Where("PK", "=", entry.PK).
			Where("SK", "=", entry.SK).
			First(&record)

		if err != nil {
			// Record not found is okay - means count is 0
			if dynamormErrors.IsNotFound(err) {
				counts[window.Start.Format(time.RFC3339)] = 0
			} else {
				r.logger.Error("failed to get rate limit record",
					zap.Error(err),
					zap.String("identifier", key.Identifier),
					zap.String("resource", key.Resource),
					zap.String("operation", key.Operation),
					zap.Time("window_start", window.Start),
				)

				// Fail open if configured
				if r.config.FailOpen {
					return &LimitDecision{
						Allowed:      true,
						CurrentCount: 0,
						Limit:        r.strategy.GetLimit(key),
						ResetsAt:     windows[0].End,
					}, nil
				}

				return nil, WrapError(err, ErrorTypeInternal, "failed to check rate limit")
			}
		} else {
			counts[window.Start.Format(time.RFC3339)] = int(record.Count)
		}
	}

	// Get limit and check if allowed
	limit := r.strategy.GetLimit(key)
	allowed := r.strategy.ShouldAllow(counts, limit)

	// Calculate total count
	totalCount := 0
	for _, count := range counts {
		totalCount += count
	}

	decision := &LimitDecision{
		Allowed:      allowed,
		CurrentCount: totalCount,
		Limit:        limit,
		ResetsAt:     windows[0].End,
	}

	// Set retry after if not allowed
	if !allowed {
		retryAfter := windows[0].End.Sub(now)
		decision.RetryAfter = &retryAfter
	}

	r.logger.Debug("rate limit check",
		zap.String("identifier", key.Identifier),
		zap.String("resource", key.Resource),
		zap.String("operation", key.Operation),
		zap.Bool("allowed", allowed),
		zap.Int("count", totalCount),
		zap.Int("limit", limit),
	)

	return decision, nil
}

// RecordRequest records that a request was made using atomic increment
func (r *DynamoRateLimiter) RecordRequest(ctx context.Context, key RateLimitKey) error {
	now := r.clock.Now()
	windows := r.strategy.CalculateWindows(now)

	if len(windows) == 0 {
		return NewError(ErrorTypeInternal, "no windows calculated")
	}

	// For now, we'll just record in the first (current) window
	window := windows[0]

	// Create the entry with keys only
	entry := &RateLimitEntry{
		Identifier:  key.Identifier,
		WindowStart: window.Start.Unix(),
		Resource:    key.Resource,
		Operation:   key.Operation,
	}
	entry.SetKeys()

	// Calculate TTL with buffer
	ttl := window.End.Unix() + int64(r.config.TTLHours*3600)

	// Atomic increment using ADD (which creates the field if it doesn't exist)
	err := r.db.Model(entry).UpdateBuilder().
		Add("Count", 1). // ADD creates the field with value 1 if it doesn't exist
		SetIfNotExists("WindowID", window.Start.Format("2006-01-02T15:04:05Z"), window.Start.Format("2006-01-02T15:04:05Z")).
		SetIfNotExists("CreatedAt", now, now). // Only set on first creation
		SetIfNotExists("Identifier", key.Identifier, key.Identifier).
		SetIfNotExists("Resource", key.Resource, key.Resource).
		SetIfNotExists("Operation", key.Operation, key.Operation).
		SetIfNotExists("WindowStart", window.Start.Unix(), window.Start.Unix()).
		SetIfNotExists("TTL", ttl, ttl). // Set TTL if new
		Set("UpdatedAt", now).           // Always update
		Execute()

	if err != nil {
		r.logger.Error("failed to record request",
			zap.Error(err),
			zap.String("identifier", key.Identifier),
			zap.String("resource", key.Resource),
			zap.String("operation", key.Operation),
		)
		return WrapError(err, ErrorTypeInternal, "failed to record request")
	}

	return nil
}

// GetUsage returns current usage statistics for a rate limit key
func (r *DynamoRateLimiter) GetUsage(ctx context.Context, key RateLimitKey) (*UsageStats, error) {
	now := r.clock.Now()

	// Get standard windows
	minuteWindow := GetMinuteWindow(now)
	hourWindow := GetHourWindow(now)

	stats := &UsageStats{
		Identifier:    key.Identifier,
		Resource:      key.Resource,
		CustomWindows: make(map[string]UsageWindow),
		CurrentMinute: UsageWindow{
			WindowStart: minuteWindow.Start,
			WindowEnd:   minuteWindow.End,
			Limit:       r.config.DefaultRequestsPerMinute,
		},
		CurrentHour: UsageWindow{
			WindowStart: hourWindow.Start,
			WindowEnd:   hourWindow.End,
			Limit:       r.config.DefaultRequestsPerHour,
		},
	}

	// Override limits if custom limits exist
	if identifierLimit, ok := r.config.IdentifierLimits[key.Identifier]; ok {
		if identifierLimit.RequestsPerMinute > 0 {
			stats.CurrentMinute.Limit = identifierLimit.RequestsPerMinute
		}
		if identifierLimit.RequestsPerHour > 0 {
			stats.CurrentHour.Limit = identifierLimit.RequestsPerHour
		}
	}

	// Get minute window count
	minuteEntry := &RateLimitEntry{
		Identifier:  key.Identifier,
		WindowStart: minuteWindow.Start.Unix(),
		Resource:    key.Resource,
		Operation:   key.Operation,
	}
	minuteEntry.SetKeys()

	var minuteRecord RateLimitEntry
	err := r.db.Model(&RateLimitEntry{}).
		Where("PK", "=", minuteEntry.PK).
		Where("SK", "=", minuteEntry.SK).
		First(&minuteRecord)

	if err == nil {
		stats.CurrentMinute.Count = int(minuteRecord.Count)
	} else if !dynamormErrors.IsNotFound(err) {
		return nil, WrapError(err, ErrorTypeInternal, "failed to get minute usage")
	}

	// Get hour window count
	hourEntry := &RateLimitEntry{
		Identifier:  key.Identifier,
		WindowStart: hourWindow.Start.Unix(),
		Resource:    key.Resource,
		Operation:   key.Operation,
	}
	hourEntry.SetKeys()

	var hourRecord RateLimitEntry
	err = r.db.Model(&RateLimitEntry{}).
		Where("PK", "=", hourEntry.PK).
		Where("SK", "=", hourEntry.SK).
		First(&hourRecord)

	if err == nil {
		stats.CurrentHour.Count = int(hourRecord.Count)
	} else if !dynamormErrors.IsNotFound(err) {
		return nil, WrapError(err, ErrorTypeInternal, "failed to get hour usage")
	}

	// Calculate daily total (simplified - in production would use GSI query)
	stats.DailyTotal = stats.CurrentHour.Count

	return stats, nil
}

// CheckAndIncrement performs an atomic check and increment operation
func (r *DynamoRateLimiter) CheckAndIncrement(ctx context.Context, key RateLimitKey) (*LimitDecision, error) {
	now := r.clock.Now()
	windows := r.strategy.CalculateWindows(now)

	if len(windows) == 0 {
		return nil, NewError(ErrorTypeInternal, "no windows calculated")
	}

	// Get the current window
	window := windows[0]
	limit := r.strategy.GetLimit(key)

	// Create the entry with keys only
	entry := &RateLimitEntry{
		Identifier:  key.Identifier,
		WindowStart: window.Start.Unix(),
		Resource:    key.Resource,
		Operation:   key.Operation,
	}
	entry.SetKeys()

	// Calculate TTL with buffer
	ttl := window.End.Unix() + int64(r.config.TTLHours*3600)

	// First, try to increment with a condition
	// This will only work if the entry already exists
	var result RateLimitEntry
	err := r.db.Model(entry).UpdateBuilder().
		Add("Count", 1).
		Set("UpdatedAt", now).
		Condition("Count", "<", limit). // Only works if Count exists and is < limit
		ExecuteWithResult(&result)

	if err == nil {
		// Success - request allowed
		decision := &LimitDecision{
			Allowed:      true,
			CurrentCount: int(result.Count),
			Limit:        limit,
			ResetsAt:     window.End,
		}

		r.logger.Debug("rate limit check passed",
			zap.String("identifier", key.Identifier),
			zap.String("resource", key.Resource),
			zap.String("operation", key.Operation),
			zap.Int64("count", result.Count),
			zap.Int("limit", limit),
		)

		return decision, nil
	}

	// Check if it's a condition failed error
	if dynamormErrors.IsConditionFailed(err) {
		// The condition failed - either Count doesn't exist or Count >= limit
		// Let's check which case it is
		var currentEntry RateLimitEntry
		err2 := r.db.Model(&RateLimitEntry{}).
			Where("PK", "=", entry.PK).
			Where("SK", "=", entry.SK).
			First(&currentEntry)

		if err2 == nil {
			// Entry exists, so Count >= limit
			decision := &LimitDecision{
				Allowed:      false,
				CurrentCount: int(currentEntry.Count),
				Limit:        limit,
				ResetsAt:     window.End,
			}
			retryAfter := window.End.Sub(now)
			decision.RetryAfter = &retryAfter

			r.logger.Debug("rate limit exceeded",
				zap.String("identifier", key.Identifier),
				zap.String("resource", key.Resource),
				zap.String("operation", key.Operation),
				zap.Int64("count", currentEntry.Count),
				zap.Int("limit", limit),
			)

			return decision, nil
		}

		// Entry doesn't exist - try to create it
		if limit > 0 {
			// Create new entry with count=1
			newEntry := &RateLimitEntry{
				Identifier:  key.Identifier,
				WindowStart: window.Start.Unix(),
				Resource:    key.Resource,
				Operation:   key.Operation,
				WindowType:  window.Key,
				WindowID:    window.Start.Format("2006-01-02T15:04:05Z"),
				Count:       1,
				CreatedAt:   now,
				UpdatedAt:   now,
				TTL:         ttl,
				Metadata:    key.Metadata,
			}
			newEntry.SetKeys()

			err3 := r.db.Model(newEntry).Create()
			if err3 == nil {
				// Successfully created
				return &LimitDecision{
					Allowed:      true,
					CurrentCount: 1,
					Limit:        limit,
					ResetsAt:     window.End,
				}, nil
			}

			// If create failed due to race condition (item now exists), retry
			if dynamormErrors.IsConditionFailed(err3) {
				return r.CheckAndIncrement(ctx, key)
			}

			// Other create errors
			if r.config.FailOpen {
				return &LimitDecision{
					Allowed:      true,
					CurrentCount: 0,
					Limit:        limit,
					ResetsAt:     window.End,
				}, nil
			}
			return nil, WrapError(err3, ErrorTypeInternal, "failed to create rate limit entry")
		}

		// Limit is 0, deny the request
		decision := &LimitDecision{
			Allowed:      false,
			CurrentCount: 0,
			Limit:        limit,
			ResetsAt:     window.End,
		}
		retryAfter := window.End.Sub(now)
		decision.RetryAfter = &retryAfter
		return decision, nil
	}

	// Other errors - fail open if configured
	if r.config.FailOpen {
		return &LimitDecision{
			Allowed:      true,
			CurrentCount: 0,
			Limit:        limit,
			ResetsAt:     window.End,
		}, nil
	}

	return nil, WrapError(err, ErrorTypeInternal, "failed to check and increment rate limit")
}

// SetClock sets the clock for testing
func (r *DynamoRateLimiter) SetClock(clock Clock) {
	r.clock = clock
}
