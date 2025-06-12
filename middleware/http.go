// Package middleware provides HTTP middleware for the limited rate limiter
package middleware

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/pay-theory/limited"
	"go.uber.org/zap"
)

// contextKey is a custom type for context keys to avoid collisions
type contextKey string

const (
	// IdentifierKey is the context key for the rate limit identifier
	IdentifierKey contextKey = "rate_limit_identifier"
)

// Options configures the rate limiting middleware
type Options struct {
	// Limiter is the rate limiter to use
	Limiter limited.RateLimiter

	// Logger for debugging and error logging (optional)
	Logger *zap.Logger

	// ExtractIdentifier extracts the identifier from the request
	// If not provided, defaults to using IP address
	ExtractIdentifier func(r *http.Request) string

	// ExtractResource extracts the resource from the request
	// If not provided, defaults to using the URL path
	ExtractResource func(r *http.Request) string

	// ExtractOperation extracts the operation from the request
	// If not provided, defaults to using the HTTP method
	ExtractOperation func(r *http.Request) string

	// ErrorHandler handles rate limit errors
	// If not provided, defaults to returning 429 Too Many Requests
	ErrorHandler func(w http.ResponseWriter, r *http.Request, decision *limited.LimitDecision)

	// OnSuccess is called when a request is allowed
	OnSuccess func(r *http.Request, decision *limited.LimitDecision)

	// OnRateLimit is called when a request is rate limited
	OnRateLimit func(r *http.Request, decision *limited.LimitDecision)

	// SkipRequest determines if a request should skip rate limiting
	SkipRequest func(r *http.Request) bool
}

// Middleware creates an HTTP middleware for rate limiting
func Middleware(opts Options) func(http.HandlerFunc) http.HandlerFunc {
	// Set defaults
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}

	if opts.ExtractIdentifier == nil {
		opts.ExtractIdentifier = defaultExtractIdentifier
	}

	if opts.ExtractResource == nil {
		opts.ExtractResource = defaultExtractResource
	}

	if opts.ExtractOperation == nil {
		opts.ExtractOperation = defaultExtractOperation
	}

	if opts.ErrorHandler == nil {
		opts.ErrorHandler = defaultErrorHandler
	}

	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			// Check if we should skip this request
			if opts.SkipRequest != nil && opts.SkipRequest(r) {
				next(w, r)
				return
			}

			// Extract rate limit key from request
			key := limited.RateLimitKey{
				Identifier: opts.ExtractIdentifier(r),
				Resource:   opts.ExtractResource(r),
				Operation:  opts.ExtractOperation(r),
				Metadata: map[string]string{
					"path":       r.URL.Path,
					"user_agent": r.UserAgent(),
					"ip":         getClientIP(r),
				},
			}

			// Check for atomic rate limiter support
			if atomicLimiter, ok := opts.Limiter.(limited.AtomicRateLimiter); ok {
				// Use atomic check and increment
				decision, err := atomicLimiter.CheckAndIncrement(r.Context(), key)
				if err != nil {
					// Log error but fail open
					opts.Logger.Error("rate limit check failed",
						zap.Error(err),
						zap.String("identifier", key.Identifier),
						zap.String("resource", key.Resource),
						zap.String("operation", key.Operation),
					)

					// Still set headers with default values when failing open
					w.Header().Set("X-RateLimit-Limit", "0")
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", "0")

					// Continue processing if rate limiter fails
					next(w, r)
					return
				}

				// Handle the decision
				handleDecision(w, r, decision, &opts, next)
				return
			}

			// Fallback to non-atomic implementation
			// Check rate limit
			decision, err := opts.Limiter.CheckLimit(r.Context(), key)
			if err != nil {
				// Log error but fail open
				opts.Logger.Error("rate limit check failed",
					zap.Error(err),
					zap.String("identifier", key.Identifier),
					zap.String("resource", key.Resource),
					zap.String("operation", key.Operation),
				)

				// Still set headers with default values when failing open
				w.Header().Set("X-RateLimit-Limit", "0")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", "0")

				// Continue processing if rate limiter fails
				next(w, r)
				return
			}

			// Record request if allowed
			if decision.Allowed {
				if err := opts.Limiter.RecordRequest(r.Context(), key); err != nil {
					opts.Logger.Error("failed to record request for rate limiting",
						zap.Error(err),
						zap.String("identifier", key.Identifier),
						zap.String("resource", key.Resource),
						zap.String("operation", key.Operation),
					)
					// Still allow the request if recording fails
				}
			}

			// Handle the decision
			handleDecision(w, r, decision, &opts, next)
		}
	}
}

// handleDecision processes the rate limit decision
func handleDecision(w http.ResponseWriter, r *http.Request, decision *limited.LimitDecision, opts *Options, next http.HandlerFunc) {
	// Calculate remaining requests
	remaining := decision.Limit - decision.CurrentCount
	if remaining < 0 {
		remaining = 0
	}

	// Add rate limit headers
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(decision.Limit))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(decision.ResetsAt.Unix(), 10))

	// Check if request is allowed
	if !decision.Allowed {
		// Add retry-after header if available
		if decision.RetryAfter != nil {
			w.Header().Set("Retry-After", strconv.Itoa(int(decision.RetryAfter.Seconds())))
		}

		// Call rate limit handler if provided
		if opts.OnRateLimit != nil {
			opts.OnRateLimit(r, decision)
		}

		// Call error handler
		opts.ErrorHandler(w, r, decision)
		return
	}

	// Call success handler if provided
	if opts.OnSuccess != nil {
		opts.OnSuccess(r, decision)
	}

	// Continue to next handler
	next(w, r)
}

// Default implementations

func defaultExtractIdentifier(r *http.Request) string {
	// Check for API key in header
	if apiKey := r.Header.Get("X-API-Key"); apiKey != "" {
		return apiKey
	}

	// Check for bearer token
	if auth := r.Header.Get("Authorization"); auth != "" && strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimPrefix(auth, "Bearer ")
	}

	// Check for identifier in context (set by auth middleware)
	if val := r.Context().Value(IdentifierKey); val != nil {
		if id, ok := val.(string); ok {
			return id
		}
	}

	// Fallback to IP address
	return getClientIP(r)
}

func defaultExtractResource(r *http.Request) string {
	// Remove query parameters
	path := r.URL.Path
	if idx := strings.Index(path, "?"); idx != -1 {
		path = path[:idx]
	}

	// Remove trailing slash
	path = strings.TrimSuffix(path, "/")

	// Return the path
	if path == "" {
		return "/"
	}
	return path
}

func defaultExtractOperation(r *http.Request) string {
	return r.Method
}

func defaultErrorHandler(w http.ResponseWriter, r *http.Request, decision *limited.LimitDecision) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	w.Write([]byte(`{"error":"rate_limit_exceeded","message":"Too many requests. Please retry later."}`))
}

// Helper functions

// getClientIP extracts the client IP address from the request
func getClientIP(r *http.Request) string {
	// Check X-Forwarded-For header (for proxies/load balancers)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// Take the first IP in the list
		if idx := strings.Index(xff, ","); idx != -1 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}

	// Check X-Real-IP header
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return xri
	}

	// Fall back to RemoteAddr
	if idx := strings.LastIndex(r.RemoteAddr, ":"); idx != -1 {
		return r.RemoteAddr[:idx]
	}

	return r.RemoteAddr
}

// WithIdentifier adds an identifier to the request context
func WithIdentifier(r *http.Request, identifier string) *http.Request {
	ctx := context.WithValue(r.Context(), IdentifierKey, identifier)
	return r.WithContext(ctx)
}
