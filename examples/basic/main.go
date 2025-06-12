package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/pay-theory/dynamorm/pkg/core"
	"github.com/pay-theory/limited"
	"go.uber.org/zap"
)

func main() {
	// Initialize logger
	logger, _ := zap.NewDevelopment()
	defer logger.Sync()

	// Initialize DynamoDB connection
	// In production, you would configure this with proper credentials
	db, err := core.NewDB(core.Config{
		Region:    "us-east-1",
		TableName: "rate-limits",
	})
	if err != nil {
		log.Fatal("Failed to initialize DynamoDB:", err)
	}

	// Create a fixed window rate limiter
	// 10 requests per minute
	strategy := limited.NewFixedWindowStrategy(time.Minute, 10)

	// Create the rate limiter
	limiter := limited.NewDynamoRateLimiter(db, nil, strategy, logger)

	// Simulate API requests
	ctx := context.Background()
	userID := "user-123"
	resource := "/api/data"

	// Make 15 requests to demonstrate rate limiting
	for i := 1; i <= 15; i++ {
		key := limited.RateLimitKey{
			Identifier: userID,
			Resource:   resource,
			Operation:  "GET",
		}

		// Use atomic check and increment
		decision, err := limiter.CheckAndIncrement(ctx, key)
		if err != nil {
			log.Printf("Error checking rate limit: %v", err)
			continue
		}

		if decision.Allowed {
			fmt.Printf("Request %d: ✅ Allowed (Count: %d/%d)\n",
				i, decision.CurrentCount, decision.Limit)
		} else {
			fmt.Printf("Request %d: ❌ Rate limited! (Count: %d/%d) Retry after: %v\n",
				i, decision.CurrentCount, decision.Limit, decision.RetryAfter)
		}

		// Simulate some processing time
		time.Sleep(100 * time.Millisecond)
	}

	// Get usage statistics
	fmt.Println("\n--- Usage Statistics ---")
	stats, err := limiter.GetUsage(ctx, limited.RateLimitKey{
		Identifier: userID,
		Resource:   resource,
		Operation:  "GET",
	})
	if err != nil {
		log.Printf("Error getting usage: %v", err)
	} else {
		fmt.Printf("Current minute: %d/%d requests\n",
			stats.CurrentMinute.Count, stats.CurrentMinute.Limit)
		fmt.Printf("Window ends at: %v\n", stats.CurrentMinute.WindowEnd)
	}
}
