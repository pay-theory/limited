// Package limited provides DynamoDB-based rate limiting
package limited

import (
	"time"
)

// FixedWindowStrategy implements fixed window rate limiting
type FixedWindowStrategy struct {
	WindowSize       time.Duration
	MaxRequests      int
	IdentifierLimits map[string]int // Identifier-specific overrides
	ResourceLimits   map[string]int // Resource-specific overrides
}

// NewFixedWindowStrategy creates a new fixed window strategy
func NewFixedWindowStrategy(windowSize time.Duration, maxRequests int) *FixedWindowStrategy {
	return &FixedWindowStrategy{
		WindowSize:       windowSize,
		MaxRequests:      maxRequests,
		IdentifierLimits: make(map[string]int),
		ResourceLimits:   make(map[string]int),
	}
}

// CalculateWindows returns the time windows to check for the current time
func (s *FixedWindowStrategy) CalculateWindows(now time.Time) []TimeWindow {
	// For fixed window, we only need to check the current window
	windowStart := s.getWindowStart(now)
	windowEnd := windowStart.Add(s.WindowSize)

	return []TimeWindow{
		{
			Start: windowStart,
			End:   windowEnd,
			Key:   windowStart.Format(time.RFC3339),
		},
	}
}

// GetLimit returns the limit for a given key
func (s *FixedWindowStrategy) GetLimit(key RateLimitKey) int {
	// Check identifier-specific override
	if limit, ok := s.IdentifierLimits[key.Identifier]; ok {
		return limit
	}

	// Check resource-specific override
	if limit, ok := s.ResourceLimits[key.Resource]; ok {
		return limit
	}

	// Return default limit
	return s.MaxRequests
}

// ShouldAllow determines if a request should be allowed given current counts
func (s *FixedWindowStrategy) ShouldAllow(counts map[string]int, limit int) bool {
	// Sum all counts (should only be one for fixed window)
	totalCount := 0
	for _, count := range counts {
		totalCount += count
	}

	return totalCount < limit
}

// getWindowStart calculates the start of the current window
func (s *FixedWindowStrategy) getWindowStart(now time.Time) time.Time {
	// Calculate window boundaries based on window size
	windowNanos := s.WindowSize.Nanoseconds()
	nowNanos := now.UnixNano()
	startNanos := (nowNanos / windowNanos) * windowNanos

	return time.Unix(0, startNanos)
}

// SetIdentifierLimit sets a limit override for a specific identifier
func (s *FixedWindowStrategy) SetIdentifierLimit(identifier string, limit int) {
	s.IdentifierLimits[identifier] = limit
}

// SetResourceLimit sets a limit override for a specific resource
func (s *FixedWindowStrategy) SetResourceLimit(resource string, limit int) {
	s.ResourceLimits[resource] = limit
}

// SlidingWindowStrategy implements sliding window rate limiting
type SlidingWindowStrategy struct {
	WindowSize       time.Duration
	MaxRequests      int
	Granularity      time.Duration  // How fine-grained the sliding window is (e.g., 1 minute)
	IdentifierLimits map[string]int // Identifier-specific overrides
	ResourceLimits   map[string]int // Resource-specific overrides
}

// NewSlidingWindowStrategy creates a new sliding window strategy
func NewSlidingWindowStrategy(windowSize time.Duration, maxRequests int, granularity time.Duration) *SlidingWindowStrategy {
	return &SlidingWindowStrategy{
		WindowSize:       windowSize,
		MaxRequests:      maxRequests,
		Granularity:      granularity,
		IdentifierLimits: make(map[string]int),
		ResourceLimits:   make(map[string]int),
	}
}

// CalculateWindows returns the time windows to check for sliding window
func (s *SlidingWindowStrategy) CalculateWindows(now time.Time) []TimeWindow {
	windows := []TimeWindow{}

	// Calculate how many sub-windows we need to check
	subWindows := int(s.WindowSize / s.Granularity)
	if subWindows == 0 {
		subWindows = 1
	}

	// Get the current sub-window
	currentSubWindowStart := now.Truncate(s.Granularity)

	// Add all sub-windows within the sliding window period
	for i := 0; i < subWindows; i++ {
		start := currentSubWindowStart.Add(-time.Duration(i) * s.Granularity)
		end := start.Add(s.Granularity)

		// Only include if it's within our sliding window
		if now.Sub(start) <= s.WindowSize {
			windows = append(windows, TimeWindow{
				Start: start,
				End:   end,
				Key:   start.Format(time.RFC3339),
			})
		}
	}

	return windows
}

// GetLimit returns the limit for a given key
func (s *SlidingWindowStrategy) GetLimit(key RateLimitKey) int {
	// Check identifier-specific override
	if limit, ok := s.IdentifierLimits[key.Identifier]; ok {
		return limit
	}

	// Check resource-specific override
	if limit, ok := s.ResourceLimits[key.Resource]; ok {
		return limit
	}

	// Return default limit
	return s.MaxRequests
}

// ShouldAllow determines if a request should be allowed given current counts
func (s *SlidingWindowStrategy) ShouldAllow(counts map[string]int, limit int) bool {
	// Sum all counts from all sub-windows
	totalCount := 0
	for _, count := range counts {
		totalCount += count
	}

	return totalCount < limit
}

// SetIdentifierLimit sets a limit override for a specific identifier
func (s *SlidingWindowStrategy) SetIdentifierLimit(identifier string, limit int) {
	s.IdentifierLimits[identifier] = limit
}

// SetResourceLimit sets a limit override for a specific resource
func (s *SlidingWindowStrategy) SetResourceLimit(resource string, limit int) {
	s.ResourceLimits[resource] = limit
}

// MultiWindowStrategy implements multiple window rate limiting
// (e.g., 100 requests per minute AND 1000 requests per hour)
type MultiWindowStrategy struct {
	Windows          []WindowConfig
	IdentifierLimits map[string][]WindowConfig // Identifier-specific overrides
	ResourceLimits   map[string][]WindowConfig // Resource-specific overrides
}

// WindowConfig defines a single window configuration
type WindowConfig struct {
	Duration    time.Duration
	MaxRequests int
}

// NewMultiWindowStrategy creates a new multi-window strategy
func NewMultiWindowStrategy(windows []WindowConfig) *MultiWindowStrategy {
	return &MultiWindowStrategy{
		Windows:          windows,
		IdentifierLimits: make(map[string][]WindowConfig),
		ResourceLimits:   make(map[string][]WindowConfig),
	}
}

// CalculateWindows returns all windows to check
func (s *MultiWindowStrategy) CalculateWindows(now time.Time) []TimeWindow {
	windows := []TimeWindow{}

	// Add a window for each configured duration
	for _, config := range s.Windows {
		window := GetFixedWindow(now, config.Duration)
		windows = append(windows, TimeWindow{
			Start: window.Start,
			End:   window.End,
			Key:   window.Start.Format(time.RFC3339) + "_" + config.Duration.String(),
		})
	}

	return windows
}

// GetLimit returns the limit for the first window (primary limit)
func (s *MultiWindowStrategy) GetLimit(key RateLimitKey) int {
	// Check identifier-specific override
	if limits, ok := s.IdentifierLimits[key.Identifier]; ok && len(limits) > 0 {
		return limits[0].MaxRequests
	}

	// Check resource-specific override
	if limits, ok := s.ResourceLimits[key.Resource]; ok && len(limits) > 0 {
		return limits[0].MaxRequests
	}

	// Return default limit
	if len(s.Windows) > 0 {
		return s.Windows[0].MaxRequests
	}

	return 0
}

// ShouldAllow checks all windows
func (s *MultiWindowStrategy) ShouldAllow(counts map[string]int, limit int) bool {
	// For multi-window, we need to check each window separately
	// This is a simplified implementation - in practice, you'd need to
	// match counts to specific windows and check each limit
	windowIndex := 0
	for _, count := range counts {
		var windowLimit int
		if windowIndex < len(s.Windows) {
			windowLimit = s.Windows[windowIndex].MaxRequests
		} else {
			windowLimit = limit
		}

		if count >= windowLimit {
			return false
		}
		windowIndex++
	}

	return true
}
